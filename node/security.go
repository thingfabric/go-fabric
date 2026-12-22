// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

// The security wiring between an inbound datagram and a served Interaction
// Model request — session lookup, MRP acknowledgement, subscriptions, PASE,
// CASE (responder and the re-establishment initiator). The reference daemon
// (examples/reference-bridge) runs on it, as every host does that builds a
// node with this package.

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// --- CASE operational identity ------------------------------------------

// caseFabric is one installed fabric's operational identity plus the
// verifier rooted at that fabric's trust anchor.
type caseFabric struct {
	identity      *sigma.Identity
	verifier      sigma.PeerVerifier
	rootPublicKey []byte
	// rootCert is the fabric's root certificate (nil on a legacy row).
	rootCert []byte
	// addNOCIPK is the operational IPK derived from AddNOC's IPKValue,
	// the identity's key until key set 0 is rotated.
	addNOCIPK [16]byte
	// ipks are the destination identifier's candidate keys: every
	// operational key of key set 0 (matter.js Fabric.destinationIdsFor,
	// Fabric.ts:403-408 at effbe2151, `keySets.allKeysForId(0)`; chip
	// CASESession.cpp:1009-1038 at 043d5633 tries every IPK epoch key)
	// and addNOCIPK.
	// identity.IPK is the current one among them (ipkCandidates).
	ipks [][16]byte
	// gen is the load that installed the identity, one more for every
	// load ([caseIdentities.load]: AddNOC, UpdateNOC, a start); a key set
	// rotation keeps it. A handshake admits its session only under the
	// generation it began with (review II, R2-P6-sec-2412).
	gen uint64
}

// peerVerifier is the verifier rooted at a fabric's trust anchor: built
// from the root certificate when the fabric row holds it, so a root-signed
// NOC's authorityKeyIdentifier is checked against the root's
// subjectKeyIdentifier (matter.js Noc.ts:174-188 at effbe2151); from the
// root's public key alone for a legacy row without it.
func peerVerifier(rcac, rootPublicKey []byte) (*mattercert.Verifier, error) {
	if len(rcac) > 0 {
		return mattercert.NewVerifierFromRCAC(rcac)
	}
	return mattercert.NewVerifier(rootPublicKey)
}

// caseIdentities holds one [caseFabric] per installed fabric and resolves an
// inbound Sigma1 to the right one.
//
// A single-identity bridge works only until a second fabric is installed —
// which Apple Home does within seconds of a pair, and which then signs
// Sigma2 under the wrong fabric's NOC for every reconnect of the first.
type caseIdentities struct {
	// claims hands each resumption id to one resume at a time
	// ([resumeClaims]; owner decision 231).
	claims resumeClaims
	// testAfterStake, a test seam, runs in a responder's install right
	// after its stake was taken; nil outside tests.
	testAfterStake func()
	// testAfterAdmit, a test seam, runs in a responder's install right
	// after the session was admitted and put establishing, before its
	// handshake completes — where an update that lands after the admit
	// closes the establishing session.
	testAfterAdmit func()
	// testBeforeRecord, a test seam, runs in a responder's completion
	// right after the session was established, before its resumption
	// record is stored — where an update that lands after the admit meets
	// the record's own check.
	testBeforeRecord func()
	// testEstablishment, a test seam, is handed each CASE adapter's
	// establishment bookkeeping as the adapter is built, so a test can
	// report the handshake's completion the bridge would report.
	testEstablishment func(*caseEstablishment)
	// testAfterCandidates, a test seam, runs in refreshIPK between its
	// read of the key set and its install.
	testAfterCandidates func()

	// refreshMu serialises refreshIPK's read of a key set and its
	// install, so of two overlapping refreshes the later read installs
	// last (review II, R3-conc-3750).
	refreshMu sync.Mutex
	// mu guards byIdx and latest.
	mu     sync.RWMutex
	byIdx  map[datatype.FabricIndex]*caseFabric
	latest *caseFabric
	logger *slog.Logger
	// clock is the certificate verifiers' time; nil is clock.System.
	clock Clock
	// groups holds key set 0, the IPK key set, per fabric; nil keeps the
	// AddNOC key alone.
	groups *groups.Manager
	// loads counts the loads: the last one's [caseFabric.gen].
	loads uint64
	// resumptions is the store the handshakes' resumption records go to;
	// [caseIdentities.persistAdmitted] removes one again that an update
	// overtook. Nil keeps every record (tests that build no node).
	resumptions store.Resumption
	// keys is the node's operational keystore
	// ([mattercore.OperationalCredentials.Keystore]): each identity signs
	// through its Signer, and a fabric without a key there does not load.
	// Nil loads identities that cannot sign (tests that build no node).
	keys contract.OperationalKeystore
}

func newCaseIdentities(logger *slog.Logger, g *groups.Manager) *caseIdentities {
	return &caseIdentities{byIdx: make(map[datatype.FabricIndex]*caseFabric), logger: logger, groups: g}
}

// ResolveSigma1Destination implements [sigma.IdentityResolver]: it recomputes
// each installed fabric's destinationID under every key of its key set 0
// and returns the one the initiator addressed, keyed on the key that
// matched. Mirrors matter.js FabricManager.findFabricFromDestinationId
// (FabricManager.ts:354-366) over Fabric.destinationIdsFor (Fabric.ts:403-408,
// every key of key set 0); the matched key then salts Sigma2 and Sigma3 as
// chip CASESession.cpp:1028-1037 at 043d5633 caches it (matter.js keys the
// salts on the AddNOC IPK alone, CaseServer.ts:248-291 at effbe2151 —
// `BD-Matter-CASE-SaltOnMatchedIPK`).
func (c *caseIdentities) ResolveSigma1Destination(destinationID [32]byte, initiatorRandom [sigma.RandomSize]byte) (*sigma.Identity, sigma.PeerVerifier, bool) {
	id, ver, _, ok := c.resolveSigma1Destination(destinationID, initiatorRandom)
	return id, ver, ok
}

// CommitResolution implements [sigma.IdentityResolver]; what a handshake
// keeps of a resolution, [handshakeResolver] keeps.
func (*caseIdentities) CommitResolution() {}

// resolveSigma1Destination is ResolveSigma1Destination, with the load the
// identity comes from ([caseFabric.gen]).
func (c *caseIdentities) resolveSigma1Destination(destinationID [32]byte, initiatorRandom [sigma.RandomSize]byte) (*sigma.Identity, sigma.PeerVerifier, uint64, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, f := range c.byIdx {
		for _, ipk := range f.ipks {
			candidate := sigma.ComputeDestinationID(
				ipk, initiatorRandom, f.rootPublicKey, f.identity.FabricID, f.identity.NodeID,
			)
			if candidate != destinationID {
				continue
			}
			if ipk == f.identity.IPK {
				return f.identity, f.verifier, f.gen, true
			}
			matched := *f.identity
			matched.IPK = ipk
			return &matched, f.verifier, f.gen, true
		}
	}
	return nil, nil, 0, false
}

// ipkCandidates returns the fabric's destination identifier keys and the
// current one: the keys of key set 0 from the group manager (empty when it
// holds none, as a store that predates AddNOC writing key set 0) and
// addNOCIPK, which matter.js seeds key set 0 with (FabricGroups.ts:35-50)
// and which stays a candidate so an initiator on the AddNOC key is
// answered whatever the group state. The current key is matter.js
// Fabric.currentDestinationIdFor's (Fabric.ts:395-397: the second-newest
// of three, else the only one), the AddNOC key without key set 0.
func (c *caseIdentities) ipkCandidates(ctx context.Context, fabricIndex datatype.FabricIndex, addNOCIPK [16]byte) (current [16]byte, ipks [][16]byte) {
	current = addNOCIPK
	if c.groups == nil {
		return current, [][16]byte{addNOCIPK}
	}
	keys, err := c.groups.IPKKeys(ctx, fabricIndex)
	if err != nil {
		c.logger.WarnContext(ctx, "case.identity.ipk_keys_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
	}
	for _, k := range keys {
		if len(k) != sigma.OperationalIPKSize {
			continue
		}
		var ipk [16]byte
		copy(ipk[:], k)
		if !slices.Contains(ipks, ipk) {
			ipks = append(ipks, ipk)
		}
	}
	if cur, err := c.groups.CurrentIPK(ctx, fabricIndex); err == nil && len(cur) == sigma.OperationalIPKSize {
		copy(current[:], cur)
	}
	if !slices.Contains(ipks, addNOCIPK) {
		ipks = append(ipks, addNOCIPK)
	}
	return current, ipks
}

// refreshIPK re-reads an installed fabric's key set 0 after a KeySetWrite
// or KeySetRemove reloaded the fabric's group state (the group manager's
// OnGroupcastChanged): the identity a later Sigma1 resolves to keys on the
// rotated set. A responder in flight keeps the identity it resolved.
// Refreshes run one at a time: the group manager calls its observers
// outside its locks, so two KeySetWrites on two sessions can refresh at
// once, and the one that read the older set must not install over — or
// in place of — the newer one.
func (c *caseIdentities) refreshIPK(ctx context.Context, fabricIndex datatype.FabricIndex) {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	c.mu.RLock()
	f, ok := c.byIdx[fabricIndex]
	c.mu.RUnlock()
	if !ok || f.identity == nil {
		return
	}
	current, ipks := c.ipkCandidates(ctx, fabricIndex, f.addNOCIPK)
	if c.testAfterCandidates != nil {
		c.testAfterCandidates()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byIdx[fabricIndex] != f {
		return
	}
	if current == f.identity.IPK && slices.Equal(ipks, f.ipks) {
		return
	}
	identity := *f.identity
	identity.IPK = current
	entry := *f
	entry.identity = &identity
	entry.ipks = ipks
	c.byIdx[fabricIndex] = &entry
	if c.latest == f {
		c.latest = &entry
	}
	c.logger.InfoContext(ctx, "case.identity.ipk_rotated", slog.Int("fabric_index", int(fabricIndex)), slog.Int("keys", len(ipks)))
}

// ResolveFabricIndex implements [sigma.FabricIndexResolver]: a resumed
// session answers as the fabric its resumption record names, not as the
// most recently installed one. Without it a controller resuming on fabric
// 1 after fabric 2 was installed got a session on fabric 2, and every
// access check failed (TC-ACL-2.10 after the reboot).
func (c *caseIdentities) ResolveFabricIndex(fabricIndex datatype.FabricIndex) (*sigma.Identity, sigma.PeerVerifier, bool) { //nolint:unparam // sigma.FabricIndexResolver's signature
	id, ver, _, ok := c.resolveFabricIndex(fabricIndex)
	return id, ver, ok
}

// resolveFabricIndex is ResolveFabricIndex, with the load the identity
// comes from ([caseFabric.gen]).
func (c *caseIdentities) resolveFabricIndex(fabricIndex datatype.FabricIndex) (*sigma.Identity, sigma.PeerVerifier, uint64, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	f, ok := c.byIdx[fabricIndex]
	if !ok || f.identity == nil {
		return nil, nil, 0, false
	}
	return f.identity, f.verifier, f.gen, true
}

// handshakeResolver is one responder handshake's identity resolver: the
// node's ([caseIdentities]), recording on the handshake's stake which
// load of which fabric's identity the handshake answers under, so an
// UpdateNOC that replaces it before the handshake installs its session
// refuses the install ([handshakeStake.of]; review II, R2-P6-sec-2412).
type handshakeResolver struct {
	ids  *caseIdentities
	held *handshakeStake
}

var (
	_ sigma.IdentityResolver    = handshakeResolver{}
	_ sigma.FabricIndexResolver = handshakeResolver{}
)

// CommitResolution implements [sigma.IdentityResolver]: the
// Sigma1 the last resolution served was accepted, so the handshake answers
// under that resolution now. A resolution for a Sigma1 the responder
// refused after resolving it is never committed (review II, decision 244).
func (r handshakeResolver) CommitResolution() { r.held.commit() }

func (r handshakeResolver) ResolveSigma1Destination(destinationID [32]byte, initiatorRandom [sigma.RandomSize]byte) (*sigma.Identity, sigma.PeerVerifier, bool) {
	id, ver, gen, ok := r.ids.resolveSigma1Destination(destinationID, initiatorRandom)
	if ok {
		r.held.resolved(id.FabricIndex, gen)
	}
	return id, ver, ok
}

func (r handshakeResolver) ResolveFabricIndex(fabricIndex datatype.FabricIndex) (*sigma.Identity, sigma.PeerVerifier, bool) {
	id, ver, gen, ok := r.ids.resolveFabricIndex(fabricIndex)
	if ok {
		r.held.resolved(fabricIndex, gen)
	}
	return id, ver, ok
}

// forget drops a removed fabric's identity, so a Sigma1 addressed to it is
// no longer answered: a fabric whose commissioning was rolled back (or
// that RemoveFabric deleted) must not keep a CASE identity — the next
// commissioning of the same fabric ID would otherwise land its sessions
// on the stale index (TC-CGEN-2.4). Returns the identity's DNS-SD names
// so the caller can withdraw the record.
func (c *caseIdentities) forget(fabricIndex datatype.FabricIndex) (compressedID [8]byte, nodeID datatype.NodeID, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.byIdx[fabricIndex]
	if !ok || entry.identity == nil {
		return compressedID, 0, false
	}
	delete(c.byIdx, fabricIndex)
	if c.latest == entry {
		c.latest = nil
		for _, e := range c.byIdx {
			c.latest = e
		}
	}
	return entry.identity.CompressedFabricID, entry.identity.NodeID, true
}

// errCASEFabricRemoved refuses the session of a CASE handshake whose
// fabric was removed while it ran.
var errCASEFabricRemoved = errors.New("node: the CASE session's fabric was removed during its handshake")

// errCASEFabricUpdated refuses a CASE session whose fabric's identity an
// UpdateNOC replaced during its handshake ([caseIdentities.admitSessionAt]).
var errCASEFabricUpdated = errors.New("node: the CASE session's fabric was updated during its handshake")

// admitSession opens the session of a completed CASE handshake on
// fabricIndex with open — unless the fabric was removed while the
// handshake ran. The responder keeps the identity it resolved at Sigma1,
// and the initiator the one it started with; a removal that ran between
// Sigma1 and the handshake's end swept the fabric's sessions before this
// one existed, which would then live on the removed index with nothing to
// end it (review II, R2-P2-sess-05, R2-P2-fabric-09). Ahead of matter.js
// (BD-Matter-CASE-RemovedFabricRefusedAtCompletion): its CaseServer
// resolves the fabric while it answers Sigma1
// (packages/protocol/src/session/case/CaseServer.ts:246 at effbe2151),
// where a fabric that is being deleted is refused
// (packages/protocol/src/fabric/FabricManager.ts:360-362), and creates
// the session with that fabric once Sigma3 is verified
// (CaseServer.ts:324-337);
// CaseServer.ts itself does not look at the fabric's state again in
// between.
//
// The identity is checked before and after the open. The removal forgets
// the identity first and closes the fabric's sessions afterwards
// (node.fabricRemoved: forget, then the bridge's EmitFabricRemoved),
// so a removal that lands between the two checks either finds this session
// open and closes it, or leaves the second check without the identity, and
// the session is closed here — the session open returned, only while it
// still holds its id.
func (c *caseIdentities) admitSession(sessions *operational.Manager, fabricIndex datatype.FabricIndex, open func() (*operational.Entry, error)) (*operational.Entry, error) {
	return c.admitSessionAt(sessions, fabricIndex, 0, open)
}

// admitSessionAt is [caseIdentities.admitSession] for a handshake that
// began under the identity of load gen (0: any): an UpdateNOC that
// replaced the identity in between — a load since — refuses the session
// as a removal does, at both checks, so no session or resumption record
// made under the old NOC outlives the update's sweep. connectedhomeip
// aborts a handshake pending on a fabric its update touches
// (src/protocols/secure_channel/CASESession.h:149-153 OnFabricUpdated →
// InvalidateIfPendingEstablishmentOnFabric, CASESession.cpp:454-465 at
// 043d5633; review II, R2-P6-sec-2412).
func (c *caseIdentities) admitSessionAt(sessions *operational.Manager, fabricIndex datatype.FabricIndex, gen uint64, open func() (*operational.Entry, error)) (*operational.Entry, error) {
	if err := c.admissible(fabricIndex, gen); err != nil {
		return nil, err
	}
	entry, err := open()
	if err != nil {
		return nil, err
	}
	if err := c.admissible(fabricIndex, gen); err != nil {
		// The entry itself, not its id: by now the id may name another
		// session or another handshake's stake (decision 159).
		sessions.CloseEntry(entry)
		return nil, err
	}
	return entry, nil
}

// persistAdmitted stores rec, the resumption record of a session admitted
// under load gen (0: any) of its fabric's identity, and checks the
// admission once more after the store: an UpdateNOC whose identity load
// and RemoveResumptionsByFabric both ran between the admit and the store
// would leave a record made under the replaced NOC (facade residual 3b of
// R2-P6-sec-2412), which [caseIdentities.dropIfReplaced] removes again.
// matter.js deletes a fabric's records when it replaces the fabric
// (packages/protocol/src/common/FailsafeContext.ts:171-174 at effbe2151);
// the update's own sweep (node.fabricUpdated) closes the session. The
// error is the store's.
func (c *caseIdentities) persistAdmitted(ctx context.Context, sessions *operational.Manager, gen uint64, rec store.ResumptionRecord) error {
	if err := sessions.PersistResumption(ctx, rec); err != nil {
		return err
	}
	c.dropIfReplaced(ctx, gen, rec)
	return nil
}

// dropIfReplaced removes rec from the store when its handshake's identity
// (load gen of rec's fabric) is no longer admissible — only while the
// peer's record is still rec: a later handshake's record stays.
func (c *caseIdentities) dropIfReplaced(ctx context.Context, gen uint64, rec store.ResumptionRecord) {
	if c.resumptions == nil || c.admissible(rec.FabricIndex, gen) == nil {
		return
	}
	cur, err := c.resumptions.GetResumptionByPeer(ctx, rec.FabricIndex, rec.PeerNodeID)
	if err != nil || !bytes.Equal(cur.ResumptionID, rec.ResumptionID) {
		return
	}
	if err := c.resumptions.RemoveResumption(ctx, rec.FabricIndex, rec.PeerNodeID); err != nil {
		c.logger.WarnContext(ctx, "case.resumption.remove_failed", slog.Int("fabric_index", int(rec.FabricIndex)), slog.Any("err", err))
	}
}

// admissible reports why a handshake that began under load gen (0: any)
// of fabricIndex's identity may not admit its session: the fabric's
// identity is gone, or another load replaced it.
func (c *caseIdentities) admissible(fabricIndex datatype.FabricIndex, gen uint64) error {
	f, ok := c.forFabric(fabricIndex)
	switch {
	case !ok:
		return fmt.Errorf("%w: fabric %d", errCASEFabricRemoved, fabricIndex)
	case gen != 0 && f.gen != gen:
		return fmt.Errorf("%w: fabric %d", errCASEFabricUpdated, fabricIndex)
	}
	return nil
}

// current returns the most recently installed identity, or nil before the
// first AddNOC.
func (c *caseIdentities) current() *caseFabric {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.latest
}

// announceIdentity returns the DNS-SD identity of one loaded fabric: the
// compressed fabric ID and node ID that name its operational
// `<compressed>-<node>._matter._tcp` instance. Reporting it from the same
// entry the CASE responder answers with is the point — announcing an
// identity the responder does not hold advertises a bridge that cannot
// complete the Sigma1 it just invited.
func (c *caseIdentities) announceIdentity(fabricIndex datatype.FabricIndex) (compressedID [8]byte, nodeID datatype.NodeID, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.byIdx[fabricIndex]
	if !ok || entry.identity == nil {
		return compressedID, 0, false
	}
	return entry.identity.CompressedFabricID, entry.identity.NodeID, true
}

// forFabric returns the loaded identity of one fabric.
func (c *caseIdentities) forFabric(fabricIndex datatype.FabricIndex) (*caseFabric, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.byIdx[fabricIndex]
	return entry, ok && entry.identity != nil
}

// fabricIdentities is what loading a fabric's CASE identity reads.
type fabricIdentities interface {
	GetFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (store.FabricRecord, error)
	GetIdentity(ctx context.Context, fabricIndex datatype.FabricIndex) (store.IdentityRecord, error)
}

// load rebuilds the identity for one fabric from its persisted rows. Called
// at boot for every already-installed fabric and again from
// OperationalCredentials' OnFabricInstalled hook after each AddNOC. The
// operational key stays in the keystore: the identity signs through the
// keystore's Signer, which signs with the key active for the fabric at
// each handshake — the activated pending key of an AddNOC or UpdateNOC,
// else the committed one — so a key the fail-safe's end discarded signs
// no handshake, whether or not this load ran again since.
func (c *caseIdentities) load(ctx context.Context, st fabricIdentities, fabricIndex datatype.FabricIndex) error {
	fabric, err := st.GetFabric(ctx, fabricIndex)
	if err != nil {
		return fmt.Errorf("get fabric %d: %w", fabricIndex, err)
	}
	identity, err := st.GetIdentity(ctx, fabricIndex)
	if err != nil {
		return fmt.Errorf("get identity %d: %w", fabricIndex, err)
	}
	var signer crypto.Signer
	if c.keys != nil {
		if !c.keys.Has(ctx, fabricIndex) {
			return fmt.Errorf("operational key %d: %w", fabricIndex, contract.ErrKeystoreFabric)
		}
		signer = c.keys.Signer(fabricIndex)
		// The key that signs must be the one the NOC certifies: a keystore
		// whose active key is another — a crash between the store's commit
		// and the keystore's, or a host keystore out of step — loads no
		// identity, rather than one whose every Sigma2 the peer refuses
		// (review W2 B5).
		if err := signerMatchesNOC(signer, identity.NOC); err != nil {
			return fmt.Errorf("operational key %d: %w", fabricIndex, err)
		}
	}
	verifier, err := peerVerifier(fabric.RootCert, fabric.RootPublicKey)
	if err != nil {
		return fmt.Errorf("peer verifier %d: %w", fabricIndex, err)
	}
	// The stored IPK is the raw AddNOC.IPKValue; the handshake keys on the
	// derived operational one — the current key of key set 0 once it is
	// rotated (ipkCandidates).
	addNOCIPK, err := sigma.DeriveOperationalIPK(identity.IPK, fabric.CompressedID)
	if err != nil {
		return fmt.Errorf("operational ipk %d: %w", fabricIndex, err)
	}
	opIPK, ipks := c.ipkCandidates(ctx, fabricIndex, addNOCIPK)

	entry := &caseFabric{
		identity: &sigma.Identity{
			NOC:                identity.NOC,
			ICAC:               identity.ICAC,
			Signer:             signer,
			NodeID:             fabric.NodeID,
			FabricID:           fabric.FabricID,
			CompressedFabricID: fabric.CompressedID,
			IPK:                opIPK,
			FabricIndex:        fabricIndex,
		},
		verifier:      verifier,
		rootPublicKey: append([]byte(nil), fabric.RootPublicKey...),
		rootCert:      append([]byte(nil), fabric.RootCert...),
		addNOCIPK:     addNOCIPK,
		ipks:          ipks,
	}
	c.mu.Lock()
	c.loads++
	entry.gen = c.loads
	c.byIdx[fabricIndex] = entry
	c.latest = entry
	c.mu.Unlock()
	c.logger.InfoContext(ctx, "case.identity.loaded",
		slog.Int("fabric_index", int(fabricIndex)),
		slog.Uint64("fabric_id", uint64(fabric.FabricID)),
		slog.Uint64("node_id", uint64(fabric.NodeID)))
	return nil
}

// errSignerNotNOCKey is a keystore whose active key for a fabric is not
// the key the fabric's NOC certifies.
var errSignerNotNOCKey = errors.New("node: the keystore's key is not the key the NOC certifies")

// signerMatchesNOC reports whether signer's public key is the NOC's.
// A host keystore's nil signer, or one without a public key, matches no
// NOC (review W2 H2). A nil *ecdsa.PrivateKey is a nil signer too: it is
// not a nil interface, and its Public would dereference the nil key (as
// secure/sigma's checkSigner; review W2 N2).
func signerMatchesNOC(signer crypto.Signer, noc []byte) error {
	if k, ok := signer.(*ecdsa.PrivateKey); signer == nil || (ok && k == nil) {
		return errSignerNotNOCKey
	}
	pub, ok := signer.Public().(*ecdsa.PublicKey)
	if !ok || pub == nil {
		return errSignerNotNOCKey
	}
	cert, err := mattercert.Decode(noc)
	if err != nil {
		return fmt.Errorf("decode the NOC: %w", err)
	}
	raw, err := pub.Bytes()
	if err != nil || !bytes.Equal(raw, cert.PublicKey) {
		return errSignerNotNOCKey
	}
	return nil
}

// --- security wiring ----------------------------------------------------

// security bundles the runtime pieces the bridge's receive path needs. They
// are returned so Stop can stop the ones that own goroutines.
type security struct {
	sessions *operational.Manager
	// lookup is the session lookup the bridge reads every session through.
	lookup *bridge.OperationalSessionLookup
	subs   *subscription.Manager
	pase   *bridge.PerExchangePaseProvider
	salts  *windowSalt
	casep  *bridge.PerExchangeCaseProvider
	// br is the node's bridge, whose CASE handshake lifetime sizes the CASE
	// provider's reaper TTL at start ([caseAdapterTTL]).
	br *Bridge
	// responderParams is what every PASE and CASE responder advertises.
	responderParams *sessionparams.Parameters
	// peerGone is the queue that ends a lost requestor's WebRTC sessions
	// on the node's cameras (webrtc_provider_peers.go).
	peerGone cameraPeerGone
}

// responderSessionParams is the SessionParameters the node's PASE and
// CASE responders advertise (PBKDFParamResponse tag 5, Sigma2's
// responderSessionParams): bridge.DefaultSessionParameters with the TCP
// roles the node serves — tcpServer for incoming, tcpClient for outgoing
// — so a peer learns them during the handshake and may open TCP to us,
// and a bitmap of 0 when TCP is off. Mirrors matter.js
// packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:204-210
// at effbe2151 (`sessions.sessionParameters = {supportedTransports:
// {tcpClient: tcpConfig.outgoing, tcpServer: tcpConfig.incoming}, …}`
// whatever the roles; review II, R2-P6-par-2905); the size bound is
// sessionparams.DefaultMaxTCPMessageSize (bridge.SessionParametersFor).
//
// maxPathsPerInvoke, when non-zero, replaces the default MaxPathsPerInvoke:
// the session parameters state the node's own (SessionManager
// sessionParameters carry basicInformation.maxPathsPerInvoke).
//
// intervals are the node's MRP intervals ([Config.Sessions]); nil is the
// defaults (ServerNetworkRuntime.ts:366 spreads sessions.intervals).
func responderSessionParams(tcp bridge.TCPConfig, maxPathsPerInvoke uint16, intervals *SessionIntervals) *sessionparams.Parameters {
	var transports uint16
	if tcp.Incoming {
		transports |= sessionparams.TransportTCPServer
	}
	if tcp.Outgoing {
		transports |= sessionparams.TransportTCPClient
	}
	p := bridge.SessionParametersFor(transports, 0)
	if maxPathsPerInvoke != 0 {
		p.MaxPathsPerInvoke = maxPathsPerInvoke
	}
	resolvedSessions(intervals).Apply(&p)
	return &p
}

// wireSecurity attaches everything between an inbound datagram and a served
// Interaction Model request: session lookup, MRP acknowledgement,
// subscriptions, PASE (commissioning) and CASE (post-commissioning).
//
// None of it is optional for a bridge meant to be commissioned and then
// read. The bridge accepts a missing piece silently — a nil PASE handler
// drops every PBKDFParamRequest at debug level and the commissioner just
// times out.
func wireSecurity(
	br *Bridge,
	st StorePort,
	root *RootClusters,
	ids *caseIdentities,
	pase paseParams,
	responderParams *sessionparams.Parameters,
	limits Limits,
	logger *slog.Logger,
	events *sessionEvents,
) (*security, error) {
	sessions := operational.NewManager(st)
	sessions.SetClock(br.Clock())

	// The session lookup is what turns a Header.SessionID on the wire into
	// decryption keys, a fabric index and a subject. The fabric and subject
	// resolvers are what the dispatcher's ACL gate reads; without them every
	// operational request is evaluated against fabric 0.
	lookup, err := bridge.NewOperationalSessionLookup(
		func(id datatype.SessionID) (*channel.Session, bool) {
			entry, err := sessions.Get(id)
			if err != nil || entry == nil {
				return nil, false
			}
			return entry.Session(), true
		},
		sessionDescriptorOf(sessions),
		bridge.SessionResolvers{
			Transport: func(id datatype.SessionID) (uint16, uint32, bool) {
				e, err := sessions.Get(id)
				if err != nil || e == nil {
					return 0, 0, false
				}
				tr, mx := e.PeerTransportParameters()
				return tr, mx, tr != 0 || mx != 0
			},
			PeerSchedule:       peerScheduleOf(sessions),
			RetransmitInterval: retransmitIntervalOf(sessions),
			MarkActiveRx: func(id datatype.SessionID) {
				if e, err := sessions.Get(id); err == nil && e != nil {
					e.MarkActiveRx()
				}
			},
			MarkActiveTx: func(id datatype.SessionID) {
				if e, err := sessions.Get(id); err == nil && e != nil {
					e.MarkActiveTx()
				}
			},
		},
	)
	if err != nil {
		return nil, err
	}
	// The required ports are attached before Start, which fixes them; an
	// attach error here is a facade defect, not a host's.
	var attachErrs []error
	attachErrs = append(attachErrs,
		br.AttachSessionLookup(lookup),
		br.AttachAckTracker(mrp.NewAckTracker(mrp.DefaultStandaloneAckDelay)))

	// The attach installs the bridge's report sender: every report of
	// the manager goes out through it (review II, R2-P6-api-0508).
	subs := subscription.NewManager(limits.subscriptionConfig(br.Clock()), logger)
	attachErrs = append(attachErrs, br.AttachSubscriptionManager(subs))
	// Three close observers, run in the order they are registered: the
	// session's subscriptions fall with it; then the bridge forgets its
	// route — closing a TCP connection whose last session it was — which
	// AttachSessionRegistry registers (bridge.SessionClosed); then the
	// node's session events.
	sessions.OnSessionClose(subs.CloseSession)
	wireSupersession(sessions, br)
	subs.SetOnSessionSubscriptionsChanged(events.subscriptionsChanged)
	attachErrs = append(attachErrs, br.AttachSessionRegistry(sessions))
	sessions.OnSessionClose(events.closed)

	// PASE, one adapter per exchange. The session id has to be allocated
	// before the adapter is built: it rides out in PBKDFParamResponse and
	// the commissioner echoes it on every later datagram, so a bridge that
	// announces one id and registers the session under another drops
	// everything the commissioner sends after Pake3.
	//nolint:contextcheck // the factory signature is fixed by the provider; the adapters it builds carry no ctx of their own
	paseProvider := bridge.NewPerExchangePaseProvider(func() *bridge.PaseAdapter {
		adapter, err := buildPaseAdapter(sessions, root, pase, responderParams)
		if err != nil {
			logger.Warn("pase.build_failed", slog.Any("err", err))
			return nil
		}
		return adapter
	})
	paseProvider.SetClock(br.Clock())
	// Not attached here: it accepts PASE only while the node's own
	// commissioning window is open (commissioning.go), as matter.js sets
	// its PASE commissioner per window (DeviceCommissioner).

	// CASE, likewise per exchange. A single responder lands in `Finished`
	// after the first Sigma3 and rejects every later Sigma1.
	caseProvider := bridge.NewPerExchangeCaseProvider(func() *bridge.CaseAdapter { //nolint:contextcheck // the adapter outlives this call; its callbacks run per handshake
		adapter, err := buildCaseAdapter(pase.life, sessions, ids, responderParams, logger, events.opened)
		if err != nil {
			logger.Warn("case.build_failed", slog.Any("err", err))
			return nil
		}
		return adapter
	})
	caseProvider.SetClock(br.Clock())
	// The attach registers the bridge's eviction observer
	// (bridge.ForgetSigma1Replied), so a reaped adapter's handshake state
	// in the bridge goes with it.
	attachErrs = append(attachErrs, br.AttachCaseHandlerProvider(caseProvider))

	// Subscription persistence and re-establishment (docs/adr/0008). The
	// store keeps each CASE subscription across a restart; after one, the
	// bridge resolves the controller over mDNS, opens CASE to it as the
	// initiator, and resumes the subscription under its old id — Start
	// calls ReestablishFormerSubscriptions once the identities are loaded.
	// Skip these and every restart costs each controller its subscription
	// liveness timeout before it re-subscribes. The operational resolver
	// is attached at Start (Node.attachOperationalResolver): its DNS-SD
	// cache is a socket, and New opens none of its own.
	br.AttachSubscriptionStore(st)
	br.AttachCaseInitiatorProvider(caseInitiatorProvider(st, sessions, ids, logger, events.opened))

	if err := errors.Join(attachErrs...); err != nil {
		return nil, fmt.Errorf("node: security ports: %w", err)
	}
	return &security{sessions: sessions, lookup: lookup, subs: subs, pase: paseProvider, salts: pase.salts, casep: caseProvider, br: br, responderParams: responderParams}, nil
}

// start runs the subscription engine and the session, PASE and CASE
// reapers until ctx — the node's lifetime — ends or [Node.Stop] stops
// them. [Node.Start] calls it, so [New] starts none of them (ADR 0026
// principle 5).
func (s *security) start(ctx context.Context) {
	s.subs.Start(ctx)
	s.sessions.StartReaper(ctx, operational.SessionIdleTimeout, time.Minute)
	s.pase.StartReaper(ctx, handshakeReapInterval, handshakeAdapterTTL)
	s.casep.StartReaper(ctx, handshakeReapInterval, s.caseReaperTTL())
}

// caseReaperTTL is the CASE provider's reaper TTL, read when the reaper
// starts: the bridge's handshake lifetime grows with the MRP pad a host
// sets after New ([bridge.Bridge.SetLocalFixedMRPBackoff]), so a TTL read at
// construction could fall below it.
func (s *security) caseReaperTTL() time.Duration {
	return caseAdapterTTL(s.br)
}

// caseInitiatorProvider prepares the CASE handshakes the bridge opens to
// re-establish former subscriptions: this node's identity on the peer's
// fabric, a reserved session id, and — when one is stored — the peer's
// resumption record, which matter.js CaseClient offers whenever it holds
// one. A completed handshake registers the session and stores the new
// resumption record, as matter.js does after every pair.
//
// onOpened, when set, learns the session id of every session a handshake
// opened (the node's OnSessionOpened).
func caseInitiatorProvider(st store.Resumption, sessions *operational.Manager, ids *caseIdentities, logger *slog.Logger, onOpened func(sessionID datatype.SessionID)) bridge.CaseInitiatorProvider {
	return func(ctx context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (*bridge.CaseInitiation, error) {
		fabric, ok := ids.forFabric(fabricIndex)
		if !ok {
			return nil, fmt.Errorf("node: no CASE identity loaded for fabric %d", fabricIndex)
		}
		// The handshake runs under this identity; an UpdateNOC that
		// replaces it before the handshake ends refuses the session
		// (admitSessionAt).
		gen := fabric.gen
		stake, err := sessions.AllocateStake()
		if err != nil {
			return nil, fmt.Errorf("allocate CASE session id: %w", err)
		}
		sessionID := stake.ID
		var (
			resumption *sigma.ResumptionRecord
			// recordParams is what the record knew of the peer's
			// parameters: the bridge composes the peer's timing from it
			// first (bridge.CaseInitiation.KnownPeerParameters) and hands
			// back the session's fallback for a field the peer's answer
			// leaves out (OnEstablished's known).
			recordParams *sessionparams.Parameters
		)
		rec, rerr := st.GetResumptionByPeer(ctx, fabricIndex, peerNodeID)
		if rerr != nil && !errors.Is(rerr, store.ErrResumptionNotFound) {
			// A store that could not answer: logged, then a full CASE
			// as without a record (WB-7d, BD-Matter-ResumptionLookupError).
			logger.WarnContext(ctx, "case.resumption.lookup_failed", slog.String("role", "initiator"), slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", rerr))
		}
		if rerr == nil {
			resumption = &sigma.ResumptionRecord{
				SharedSecret: rec.SharedSecret,
				ResumptionID: rec.ResumptionID,
				FabricIndex:  fabricIndex,
				PeerNodeID:   peerNodeID,
				PeerCATs:     rec.CASEAuthTags,
			}
			recordParams = &rec.SessionParameters
		}
		initiator, err := sigma.NewPeerInitiator(sigma.InitiatorConfig{
			Identity:      fabric.identity,
			Verifier:      fabric.verifier,
			SessionID:     sessionID,
			PeerNodeID:    peerNodeID,
			RootPublicKey: fabric.rootPublicKey,
			Resumption:    resumption,
		})
		if err != nil {
			sessions.ReleaseStake(stake)
			return nil, err
		}
		localNodeID := fabric.identity.NodeID
		return &bridge.CaseInitiation{
			Initiator:           initiator,
			CompressedFabricID:  fabric.identity.CompressedFabricID,
			KnownPeerParameters: recordParams,
			OnEstablished: func(ctx context.Context, res sigma.InitiatorResult, known *sessionparams.Parameters) error {
				entry, err := ids.admitSessionAt(sessions, fabricIndex, gen, func() (*operational.Entry, error) {
					// The install takes the stake, not the bare id: a stake an
					// allocation at a full table took over installs nothing
					// (operational.ErrStakeLost, N3-findev-1).
					// The responder's SessionParameters, when sent, are
					// recorded on the entry before it enters the table;
					// known fills what its answer leaves out
					// (operational.Manager.OpenFromSigmaAsInitiator) — the
					// bridge decides it: the record on a resumption, the
					// composed record → TXT timing after a Sigma2 without
					// SessionParameters, nothing after one with them.
					return sessions.OpenFromSigmaAsInitiator(stake, fabricIndex, localNodeID, res.PeerNodeID, res.PeerSessionID, res.PeerCATs, res.Keys, res.PeerSessionParams, known)
				})
				if err != nil {
					return err
				}
				if onOpened != nil {
					onOpened(entry.SessionID())
				}
				// This handshake is an initiator's, yet the record is
				// saved without the role (Initiator false) on purpose: the
				// node reaches it only to re-establish former subscriptions
				// (bridge.reestablishPeer), whose targets are peers that
				// connected to the node, so the record counts against the
				// responder's cap of 16 per fabric, as theirs would. Setting
				// Initiator
				// would move it under the client's cap of 1024, which any
				// subscriber could then fill (review II, Fable read of
				// R2-P7-sec-01; BD-Matter-ResumptionRecordsPerFabric).
				rec := store.ResumptionRecord{
					FabricIndex: fabricIndex, PeerNodeID: res.PeerNodeID, ResumptionID: res.ResumptionID,
					SharedSecret: res.SharedSecret, CASEAuthTags: res.PeerCATs,
				}
				rec.SessionParameters = initiatorRecordParameters(res, recordParams, known)
				if err := ids.persistAdmitted(ctx, sessions, gen, rec); err != nil {
					logger.DebugContext(ctx, "case.initiator.resumption_persist", slog.Any("err", err))
				}
				return nil
			},
			OnAbandoned: func() { sessions.ReleaseStake(stake) },
		}, nil
	}
}

// initiatorRecordParameters is the session parameters the node's
// initiator saves in its new resumption record: what the session knows
// of the peer — on a resumption the old record's parameters with the
// Sigma2Resume's laid over them; after a full CASE the old record's
// parameters — what the node knew before, standing in for matter.js's
// unsecured session — with, when the Sigma2 stated none, the intervals
// the session ran on (known, the bridge's composed record → TXT timing)
// laid over them, so a peer that reports nothing keeps what was known of
// it; and, when the Sigma2 stated SessionParameters, the Sigma2's laid
// over them with the three intervals reset first, each the Sigma2's or
// the spec default. The record keeps what the session knows of the peer,
// as matter.js stores the session's merged parameters
// (packages/protocol/src/session/case/CaseClient.ts:218, full CASE :365,
// at effbe2151): `{...exchange.session.parameters,
// ...(responderSessionParams ?? {})}` (:252-255) after the unsecured
// session's intervals were replaced by the Sigma2's (:246-248); and it
// keeps the last report when a session reported nothing
// (peer/PeerDescriptor.ts:141-143).
func initiatorRecordParameters(res sigma.InitiatorResult, recordParams, known *sessionparams.Parameters) sessionparams.Parameters {
	var p sessionparams.Parameters
	if recordParams != nil {
		p = *recordParams
	}
	switch {
	case res.Resumed:
		return exchange.Overlay(p, res.PeerSessionParams)
	case res.PeerSessionParams == nil:
		return exchange.Overlay(p, known)
	default:
		p.SessionIdleInterval, p.SessionActiveInterval, p.SessionActiveThreshold = 0, 0, 0
		return exchange.Overlay(p, res.PeerSessionParams)
	}
}

// sessionDescriptorOf answers a session's [bridge.SessionDescriptor] from
// one read of its operational entry. Of the parts, only the fabric changes
// while the session lives — [operational.Manager.AdoptFabricIndex] rewrites
// it under the entry's lock when AddNOC adopts a PASE session — and it is
// read once, under that lock ([operational.Entry.FabricIndex]). The PASE
// mark is fixed when the entry is built, and the peer node, its CATs and
// this node's own node id when its [channel.Session] is: none of them can
// change between this read and the fabric's, so the descriptor is one
// state the session had. An entry without a session (a placeholder
// [operational.Manager.Get] does not hand out) is unknown.
func sessionDescriptorOf(sessions *operational.Manager) func(datatype.SessionID) (bridge.SessionDescriptor, bool) {
	return func(id datatype.SessionID) (bridge.SessionDescriptor, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil || e.Session() == nil {
			return bridge.SessionDescriptor{}, false
		}
		mode := datatype.AuthModeCASE
		if e.IsPASE() {
			mode = datatype.AuthModePASE
		}
		return bridge.SessionDescriptor{
			AuthMode:    mode,
			Fabric:      e.FabricIndex(),
			PeerNodeID:  e.Session().PeerNodeID(),
			PeerCATs:    e.Session().PeerCATs(),
			LocalNodeID: e.Session().LocalNodeID(),
		}, true
	}
}

// retransmitIntervalOf answers the base interval of a (re)transmission on
// a session from its entry: the interval the peer advertised for its
// state now, active or idle, the spec default where it advertised none
// ([operational.Entry.RetransmitBaseInterval]). Without it the bridge's
// tracker sent every secure-session retransmission on the 500 ms idle
// default whatever the peer advertised. Mirrors matter.js
// packages/protocol/src/protocol/MessageChannel.ts:268-275 at effbe2151
// (every transmission takes the peer's session parameters and
// isPeerActive) into packages/protocol/src/protocol/MRP.ts:162-190 (the
// base `isPeerActive ? activeInterval : idleInterval`, :181).
func retransmitIntervalOf(sessions *operational.Manager) func(datatype.SessionID, time.Time) (time.Duration, bool) {
	return func(id datatype.SessionID, now time.Time) (time.Duration, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil {
			return 0, false
		}
		return e.RetransmitBaseInterval(now), true
	}
}

// peerScheduleOf answers a session's peer MRP schedule from its entry
// ([operational.Entry.PeerMRPSchedule]; review II, F-db021da0-13).
func peerScheduleOf(sessions *operational.Manager) func(datatype.SessionID) (time.Duration, time.Duration, time.Duration, bool, bool) {
	return func(id datatype.SessionID) (time.Duration, time.Duration, time.Duration, bool, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil {
			return 0, 0, 0, false, false
		}
		idle, active, threshold, peerActive := e.PeerMRPSchedule()
		return idle, active, threshold, peerActive, true
	}
}

// paseParams is the commissioning secret in the shape the SPAKE2+ verifier
// needs it.
type paseParams struct {
	passcode   uint32
	iterations int
	// salts is the salt of the basic window open now ([windowSalt]).
	salts *windowSalt
	// life is the node's lifetime: the fail-safe a PASE session arms
	// lives under it, so Stop ends its watcher.
	life context.Context
}

// buildPaseAdapter wires one PASE exchange end to end: PBKDF parameters out,
// SPAKE2+ verifier in, and on success an operational session registered under
// the pre-allocated id with the attestation challenge handed to
// OperationalCredentials.
func buildPaseAdapter(sessions *operational.Manager, root *RootClusters, p paseParams, responderParams *sessionparams.Parameters) (*bridge.PaseAdapter, error) {
	if !setup.IsValidSetupPIN(p.passcode) {
		return nil, errSetupPIN
	}
	salt, vc, err := p.salts.current()
	if err != nil {
		return nil, err
	}
	return buildPaseAdapterFromContext(p.life, sessions, root, vc, salt, p.iterations, responderParams)
}

// windowSalt is the PBKDF salt of the node's basic commissioning window
// — its own window and an administrator's basic window, both answered
// with the configured passcode — with the verifier context built from it.
// A fresh 32-byte salt is drawn per window open, as matter.js draws one
// for the PASE server of every window it opens
// (packages/protocol/src/protocol/DeviceCommissioner.ts:128-135, :246 at
// effbe2151); nothing stores it, a commissioner learns it from the
// PBKDFParamResponse of the window it uses (review II, decision 251).
// connectedhomeip answers every basic window with the provisioned salt
// (src/app/server/CommissioningWindowManager.cpp:343-346 at 043d5633);
// the node follows matter.js.
type windowSalt struct {
	passcode   uint32
	iterations int

	mu       sync.Mutex
	openedAt time.Time
	salt     []byte
	vc       *spake2.VerifierContext
	// ended: the window the salt was drawn for is no longer open.
	ended bool
}

// renew draws the salt of the window opened at openedAt, unless it was
// drawn for that open already: the same open instant and no close since.
func (w *windowSalt) renew(openedAt time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.salt != nil && !w.ended && w.openedAt.Equal(openedAt) {
		return nil
	}
	return w.drawLocked(openedAt)
}

// end marks the window the salt was drawn for as no longer open, so the
// next open draws a fresh one even at the same instant.
func (w *windowSalt) end() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.ended = true
	w.mu.Unlock()
}

// current is the salt of the window open now and its verifier context;
// the first call before any window drew one draws it.
func (w *windowSalt) current() ([]byte, *spake2.VerifierContext, error) {
	if w == nil {
		return nil, nil, errors.New("node: no PBKDF salt source")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.salt == nil {
		if err := w.drawLocked(time.Time{}); err != nil {
			return nil, nil, err
		}
	}
	if w.vc == nil {
		// Derived on the first exchange of the window, not in the window's
		// transition, which keeps the transition hook short: one
		// PBKDFParamRequest that arrives before the hook attached the
		// acceptor waits for it (Bridge.awaitPaseAcceptorOfOpening), at
		// most paseWindowSettleBound.
		vc, err := spake2.NewVerifierContext(w.passcode, w.salt, w.iterations)
		if err != nil {
			return nil, nil, fmt.Errorf("spake2 verifier context: %w", err)
		}
		w.vc = vc
	}
	return w.salt, w.vc, nil
}

func (w *windowSalt) drawLocked(openedAt time.Time) error {
	salt, err := bridge.RandomSalt()
	if err != nil {
		return err
	}
	w.openedAt, w.salt, w.vc, w.ended = openedAt, salt, nil, false
	return nil
}

// buildPaseAdapterFromContext is the passcode-independent half of
// buildPaseAdapter, shared with the enhanced commissioning window, whose
// verifier arrives precomputed from the commissioner (commissioning.go).
//
// life is the node's lifetime, under which the PASE auto-armed fail-safe's
// expiry watcher runs (cluster/core GeneralCommissioning
// watchFailSafeExpiry): [Node.Stop] cancels it, so a stopped node leaves
// no watcher behind (W5-ex-06).
func buildPaseAdapterFromContext(life context.Context, sessions *operational.Manager, root *RootClusters, vc *spake2.VerifierContext, salt []byte, iterations int, responderParams *sessionparams.Parameters) (*bridge.PaseAdapter, error) {
	stake, err := sessions.AllocateStake()
	if err != nil {
		return nil, fmt.Errorf("allocate PASE session id: %w", err)
	}
	sessionID := stake.ID
	adapter := bridge.NewPaseAdapterWithFactory(func(transcript []byte) *spake2.Verifier {
		return spake2.NewVerifier(vc, nil, nil, transcript)
	})
	adapter.SetPBKDFParams(uint32(iterations), salt, sessionID) //nolint:gosec // NewVerifierContext / the window's command validation bound the iteration count
	// The staked id goes back when the handshake can no longer finish
	// (review II, R2-P3-lan-dev-02) — this handshake's stake only, which
	// leaves a live session and another handshake's stake alone
	// (R2-P3-dr-dev-07).
	adapter.SetOnUnfinished(func(datatype.SessionID) { sessions.ReleaseStake(stake) })
	// Our session parameters, the TCP roles included (PaseServer.ts:158
	// responderSessionParams = sessions.sessionParameters); nil keeps the
	// adapter's defaults.
	if responderParams != nil {
		p := *responderParams
		adapter.SetResponderSessionParams(&p)
	}
	adapter.SetOnSessionEstablished(func(sharedSecret []byte, peerSessionID datatype.SessionID) error {
		// Ke has served once the session's keys are derived from it, and
		// this is the only copy outside the handshake's verifier
		// (bridge.PaseSessionEstablished): overwritten on every way out.
		// Best effort, within Go's limits (secure/sigma/zero.go);
		// connectedhomeip clears the same
		// (src/crypto/CHIPCryptoPALOpenSSL.cpp:1151-1152 at 043d5633,
		// `ClearSecretData(Kae)`; review II, W1-sec-05, owner decision 6).
		defer clear(sharedSecret)
		// PASE predates the fabric, so both node ids are zero.
		// The install takes the stake, not the bare id: a stake an
		// allocation at a full table took over installs nothing
		// (operational.ErrStakeLost, decision 159).
		//
		// The commissioner's SessionParameters size the session's
		// retransmissions and name its transports — matter.js
		// PaseServer.ts:201 at effbe2151 `reportedSessionParameters:
		// initiatorSessionParams`. They are recorded on the entry before it
		// enters the table, as matter.js fixes them in the session's
		// constructor (NodeSession.ts:105, Session.ts:103) before it
		// registers the session (NodeSession.ts:163-165).
		entry, err := sessions.OpenFromPase(stake, 0, 0, peerSessionID, sharedSecret, adapter.PeerSessionParams())
		if err != nil {
			sessions.ReleaseStake(stake)
			return err
		}
		// Matter §5.5 floor: arm a fail-safe if the commissioner has
		// not, so an abandoned attempt still rolls back. A session whose
		// arm is refused — a fail-safe rollback ended it, its PASE close
		// possibly naming the sessions before this one existed — is
		// closed, and the handshake fails: no PASE session stays without
		// a fail-safe (connectedhomeip
		// src/app/server/CommissioningWindowManager.cpp:279-281 at
		// 043d5633, MarkForEviction and HandleFailedAttempt; review II,
		// R2-P3-pase-03).
		if err := root.failSafe.ArmOnPaseSession(life, sessionID); err != nil {
			sessions.CloseEntry(entry)
			return fmt.Errorf("node: the PASE session's fail-safe: %w", err)
		}
		return nil
	})
	return adapter, nil
}

// handshakeStake is the session id stake one CASE responder handshake
// holds: the id it announces, staked anew when the handshake starts over.
// Only this stake is ever released, never whatever holds its id now
// (review II, R2-P3-dr-dev-07).
type handshakeStake struct {
	sessions *operational.Manager
	// ids, when set, judges the identity the handshake answers under:
	// fabric and gen, which the handshake's resolver records
	// (handshakeResolver).
	ids    *caseIdentities
	mu     sync.Mutex
	stake  operational.Stake
	fabric datatype.FabricIndex
	gen    uint64
	// pending is the resolution of the Sigma1 being judged, committed to
	// fabric and gen only once the responder accepts it
	// ([handshakeResolver.CommitResolution]).
	pending       bool
	pendingFabric datatype.FabricIndex
	pendingGen    uint64
}

// answers records that the handshake answers under load gen of fabric's
// identity.
func (h *handshakeStake) answers(fabric datatype.FabricIndex, gen uint64) {
	h.mu.Lock()
	h.fabric, h.gen, h.pending = fabric, gen, false
	h.mu.Unlock()
}

// resolved records the resolution of the Sigma1 being judged: load gen of
// fabric's identity. It stands for the handshake only once committed.
func (h *handshakeStake) resolved(fabric datatype.FabricIndex, gen uint64) {
	h.mu.Lock()
	h.pending, h.pendingFabric, h.pendingGen = true, fabric, gen
	h.mu.Unlock()
}

// commit makes the pending resolution the handshake's: its Sigma1 was
// accepted.
func (h *handshakeStake) commit() {
	h.mu.Lock()
	if h.pending {
		h.fabric, h.gen, h.pending = h.pendingFabric, h.pendingGen, false
	}
	h.mu.Unlock()
}

// renew stakes an id for a handshake whose Sigma1 the responder accepted —
// its first, or one that starts over — and releases the stake it held
// before, if any: the responder's [sigma.Responder.SetSessionIDRenewer]
// source.
func (h *handshakeStake) renew(datatype.SessionID) (datatype.SessionID, bool) {
	next, err := h.sessions.AllocateStake()
	if err != nil {
		return 0, false
	}
	h.mu.Lock()
	previous := h.stake
	h.stake = next
	h.mu.Unlock()
	h.sessions.ReleaseStake(previous)
	return next.ID, true
}

// of returns the stake when it is the one of id, the id the handshake
// announced, and the identity the handshake answers under is still its
// fabric's — no UpdateNOC replaced it since (review II, R2-P6-sec-2412);
// otherwise the zero Stake, which every install refuses
// ([operational.ErrStakeLost]).
func (h *handshakeStake) of(id datatype.SessionID) operational.Stake {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stake.ID != id {
		return operational.Stake{}
	}
	if h.ids != nil && h.gen != 0 && h.ids.admissible(h.fabric, h.gen) != nil {
		return operational.Stake{}
	}
	return h.stake
}

// genOf is the load of fabric's identity the handshake answers under, 0
// when the handshake resolved another fabric or none: generations are one
// counter over every fabric, so another fabric's would refuse a good
// session (review II, R2-P6-sec-2412).
func (h *handshakeStake) genOf(fabric datatype.FabricIndex) uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fabric != fabric {
		return 0
	}
	return h.gen
}

// release releases the stake when it is the one of id, the id the
// handshake announced.
func (h *handshakeStake) release(id datatype.SessionID) {
	h.mu.Lock()
	s := h.stake
	h.mu.Unlock()
	if s.ID == id {
		h.sessions.ReleaseStake(s)
	}
}

// buildCaseAdapter wires one CASE exchange: a responder seeded from the
// current operational identity, the multi-fabric destination resolver, and on
// success an operational session registered under whichever id the
// handshake ended up using.
//
// onOpened, when set, learns the id of the session the handshake opened
// (the node's OnSessionOpened).
//
// life is the node's lifetime: the resumption store calls run under its
// values without its cancellation (context.WithoutCancel), so a
// handshake that completes while Stop runs still saves its record.
func buildCaseAdapter(life context.Context, sessions *operational.Manager, ids *caseIdentities, responderParams *sessionparams.Parameters, logger *slog.Logger, onOpened func(sessionID datatype.SessionID)) (*bridge.CaseAdapter, error) {
	current := ids.current()
	// The handshake stakes its session id once its Sigma1 is accepted, not
	// here: a Sigma1 that starts no handshake stakes nothing, so it cannot
	// close the least recently active session at a full table (review II,
	// R2-P3-dr-dev-08). The responder is built without an id and takes it
	// from the renewer ([sigma.Responder.SetSessionIDRenewer]).
	held := &handshakeStake{sessions: sessions, ids: ids}

	identity := (*sigma.Identity)(nil)
	var verifier sigma.PeerVerifier
	if current != nil {
		identity, verifier = current.identity, current.verifier
		held.answers(current.identity.FabricIndex, current.gen)
	} else {
		// Sigma1 before any AddNOC: give the responder an ephemeral key so
		// the handshake fails as a signature mismatch rather than a nil
		// dereference. Nothing can succeed here — there is no fabric yet.
		ephemeral, genErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if genErr != nil {
			return nil, fmt.Errorf("ephemeral CASE key: %w", genErr)
		}
		identity = &sigma.Identity{Signer: ephemeral}
		verifier = rejectingVerifier{}
	}

	responder := sigma.NewResponder(identity, verifier, 0)
	responder.SetIdentityResolver(handshakeResolver{ids: ids, held: held})
	// Our session parameters ride in Sigma2 (CaseServer.ts:280
	// responderSessionParams: sessions.sessionParameters); nil leaves
	// NewCaseAdapter's defaults.
	if responderParams != nil {
		p := *responderParams
		responder.SetSessionParameters(&p)
	}
	// The handshake's id, staked when its Sigma1 is accepted; a second
	// Sigma1 on the same exchange — Apple grafts its iCloud companion
	// fabric onto one — must not reuse the first session's slot.
	responder.SetSessionIDRenewer(held.renew)

	// Session resumption as the responder (Matter §4.13.2.4): a Sigma1
	// presenting a resumption id this node issued resumes with
	// Sigma2_Resume instead of a full handshake. matter.js CaseServer looks
	// the record up in SessionManager and saves a fresh one for every
	// session that became established: after the initiator's success
	// report on a resume, after the Success's send on a full handshake
	// (packages/protocol/src/session/case/CaseServer.ts:213-226, :339-367
	// at effbe2151). Here the record is built at the install and saved at
	// the handshake's completion ([caseEstablishment.complete];
	// F-b25ed960-37); TC-SC-3.2 checks the resume.
	storeCtx := context.WithoutCancel(life)
	responder.SetResumptionStore(resumptionLookup{ctx: storeCtx, sessions: sessions, claims: &ids.claims, logger: ids.logger})

	adapter := bridge.NewCaseAdapter(responder)
	// The staked id goes back when the handshake fails or its adapter is
	// dropped unfinished (review II, R2-P3-lan-dev-02) — this handshake's
	// stake only, which leaves a live session and another handshake's
	// stake alone (R2-P3-dr-dev-07).
	adapter.SetOnUnfinished(held.release)
	// The session is installed establishing; the bridge reports its
	// handshake's end ([caseEstablishment]).
	establishing := newCaseEstablishment(storeCtx, adapter, sessions, ids, logger, onOpened)
	adapter.SetOnEstablished(func(est sigma.Established) error {
		// Everything is taken from the session the handshake step built
		// (est) rather than captured at factory time — the destination
		// resolver may have landed on a different fabric than the one
		// seeded above, and the session id may have been renewed — and
		// rather than read back off the responder, which a Sigma1 landing
		// meanwhile renews: a session would carry one handshake's keys
		// under another's identity (review II, R5-sec-5101).
		fabricIndex := identity.FabricIndex
		localNodeID := identity.NodeID
		if est.IdentityOK {
			fabricIndex, localNodeID = est.FabricIndex, est.LocalNodeID
		}
		peerNodeID, peerCATs, effectiveID := est.PeerNodeID, est.PeerCATs, est.SessionID
		peerSessionID, keys := est.PeerSessionID, est.Keys
		// A resume holds its record's id from acceptance
		// ([resumptionLookup.ClaimResumptionID]) until the record is
		// replaced at its establishment, or gives it back when it installs
		// nothing or its handshake ends without an established session
		// ([caseEstablishment.complete]).
		var presented []byte
		if est.Resume.Resumed {
			presented = est.Resume.PresentedResumptionID
		}
		// The initiator's Sigma1 SessionParameters size the session's
		// retransmissions and name its transports (matter.js
		// CaseServer.ts:334 at effbe2151, :196 on resumption, →
		// NodeSession.ts:105 → Session.ts:103); they are recorded on the
		// entry before it enters the table, as matter.js registers the
		// session only after its constructor (NodeSession.ts:163-165).
		var peerParams *sessionparams.Parameters
		if est.PeerSessionParamsOK {
			p := est.PeerSessionParams
			peerParams = &p
		}
		// Admitted under the load the handshake answered under: an update
		// that lands after the stake was taken refuses the install
		// (review II, R2-P6-sec-2412).
		gen := held.genOf(fabricIndex)
		entry, openErr := ids.admitSessionAt(sessions, fabricIndex, gen, func() (*operational.Entry, error) {
			// The install takes this handshake's stake, not the bare id:
			// a stake an allocation at a full table took over installs
			// nothing (operational.ErrStakeLost, N3-findev-1).
			stake := held.of(effectiveID)
			if ids.testAfterStake != nil {
				ids.testAfterStake()
			}
			// Establishing: the pickers, the listing and the per-peer cap
			// leave it out until the adapter reports the handshake
			// completed ([caseEstablishment.complete]).
			return sessions.OpenEstablishing(stake, fabricIndex, localNodeID, peerNodeID, peerSessionID, peerCATs, keys, peerParams)
		})
		if openErr != nil {
			held.release(effectiveID)
			ids.claims.release(presented)
			return openErr
		}
		// The record the peer resumes from next time: the id this
		// handshake issued (Sigma2's, or the fresh one Sigma2_Resume
		// carried) with the session's shared secret. Built here, from the
		// handshake's own value — the singleton adapter's responder may
		// serve another Sigma1 before the completion — and saved once the
		// session is established ([caseEstablishment.complete]).
		pending := &pendingCASE{entry: entry, gen: gen, presented: presented}
		if id, secret := est.ResumptionID, est.SharedSecret; len(id) == 16 && len(secret) > 0 {
			// With the initiator's session parameters, as a CASE client
			// that resumes from the same record keeps them (review II,
			// Fable P-5). A resumed session keeps the parameters of the
			// record it resumed from, the id alone renewed — matter.js
			// re-saves the old record with the new id (CaseServer.ts:223,
			// :226 at effbe2151; Fable P-5a).
			params := est.PeerSessionParams
			if est.Resume.Resumed {
				if prev, err := sessions.LookupResumption(storeCtx, est.Resume.PresentedResumptionID); err == nil {
					params = prev.SessionParameters
				}
			}
			pending.rec = store.ResumptionRecord{
				FabricIndex: fabricIndex, PeerNodeID: peerNodeID, ResumptionID: id, SharedSecret: secret,
				CASEAuthTags: peerCATs, SessionParameters: params,
			}
			pending.hasRec = true
		}
		establishing.put(pending)
		// Installed, not yet established: the bridge's report of the
		// completed handshake establishes it, and case.session_established
		// is logged there (caseEstablishment.complete; owner decision 353).
		logger.Debug("case.session_establishing",
			slog.Int("session_id", int(entry.SessionID())),
			slog.Int("fabric_index", int(fabricIndex)),
			slog.Uint64("node_id", uint64(peerNodeID)))
		return nil
	})
	return adapter, nil
}

// caseEstablishment holds the sessions one CASE adapter installed
// establishing, by id, until the bridge reports their handshake completed
// — a new session at its Success's first transmission, a resumed one at
// the initiator's Success — or failed ([caseEstablishment.complete]).
// Until then no picker returns a session and the per-peer cap leaves it
// out; the host learns of it (onOpened) once it is established, as
// matter.js's SessionsBehavior and DeviceAdvertiser observe the
// established set (packages/node/src/behavior/system/sessions/SessionsBehavior.ts:51-53,
// packages/protocol/src/protocol/DeviceAdvertiser.ts:116; the set:
// packages/protocol/src/session/SessionManager.ts:383-385, :1266-1284;
// case/CaseServer.ts:186-219, :324-354 at effbe2151). A resumed session
// waiting for the initiator's Success has a deadline; at its expiry the
// bridge reports the handshake failed ([bridge.CaseAdapter], the resume's
// wait). The resumption record built at the install is saved once the
// session is established, and never for one that is not
// ([caseEstablishment.complete]). An entry is the installed
// session itself, so the completion or the close reaches that session and
// never another one that holds its id by then (decision 159).
type caseEstablishment struct {
	// ctx is what the record's save runs under: the node's lifetime
	// without its cancellation ([buildCaseAdapter]).
	ctx      context.Context //nolint:containedctx // the node's lifetime values, held by the per-exchange adapter
	sessions *operational.Manager
	// ids saves an established session's record and holds the resume
	// claims ([caseIdentities.persistAdmitted], [resumeClaims]).
	ids *caseIdentities
	// onOpened, when set, learns the id of every session established (the
	// node's OnSessionOpened).
	onOpened func(sessionID datatype.SessionID)
	// logger logs each session established (case.session_established).
	logger *slog.Logger

	// afterPut is ids.testAfterAdmit: a test seam run after each put.
	afterPut func()

	mu      sync.Mutex
	entries map[datatype.SessionID]*pendingCASE
}

// pendingCASE is a session installed establishing with what its
// establishment saves: the resumption record built at the install (hasRec),
// the identity load gen the handshake answered under, and the resumption
// id a resume presented, claimed until the record is replaced or the
// resume ends without a session ([resumeClaims]).
type pendingCASE struct {
	entry     *operational.Entry
	rec       store.ResumptionRecord
	hasRec    bool
	gen       uint64
	presented []byte
}

// discard ends p without a save: the presented id goes back, the record's
// copy of the shared secret is cleared.
func (p *pendingCASE) discard(claims *resumeClaims) {
	claims.release(p.presented)
	clear(p.rec.SharedSecret)
}

// newCaseEstablishment is the bookkeeping of adapter, whose completion hook
// it installs ([bridge.CaseAdapter.SetOnEstablishmentCompletion]).
func newCaseEstablishment(ctx context.Context, adapter *bridge.CaseAdapter, sessions *operational.Manager, ids *caseIdentities, logger *slog.Logger, onOpened func(sessionID datatype.SessionID)) *caseEstablishment {
	e := &caseEstablishment{ctx: ctx, sessions: sessions, ids: ids, onOpened: onOpened, logger: logger, afterPut: ids.testAfterAdmit}
	adapter.SetOnEstablishmentCompletion(e.complete)
	if ids.testEstablishment != nil {
		ids.testEstablishment(e)
	}
	return e
}

// complete is the bridge's report on the session sessionID installed
// establishing: completed, it is established — the pickers see it, the
// per-peer cap runs — the host learns of it and its resumption record is
// saved; failed, it is closed and nothing is saved. It reports whether the
// session is established: false also for one closed while it was
// establishing, whose record is not saved either (matter.js
// CaseServer.ts:213-219, :339-354, :377-386 at effbe2151). A session not
// installed establishing here reports completed.
//
// The save follows the establishment, as matter.js saves only for an
// established session: on a resume after the initiator's Success
// (CaseServer.ts:213-226 at effbe2151), on a full handshake after the
// Success's send (:339-367) — whether that send was acknowledged, gave up
// or failed once it went out. A resume that is not confirmed leaves the
// presented record in the store and gives its id back: matter.js resumes
// from a copy (SessionManager.ts:968-978) and never saves for it. One
// instant differs: the bridge completes a full handshake at the Success's
// first transmission, so the record is saved then, where matter.js saves
// it once the send's acknowledgement wait ended; the outcome is the same in
// every branch.
func (s *caseEstablishment) complete(sessionID datatype.SessionID, completed bool) bool {
	p := s.take(sessionID)
	if p == nil {
		return completed
	}
	entry := p.entry
	if !completed {
		s.sessions.CloseEntry(entry)
		p.discard(&s.ids.claims)
		return false
	}
	if !s.sessions.CompleteEstablishment(entry) {
		p.discard(&s.ids.claims)
		return false
	}
	// Logged as the session is established — the state the pickers, the
	// per-peer cap and OnSessionOpened see — not as it was installed:
	// one meaning of "established" for state and log (owner decision 353).
	if s.logger != nil {
		var peer datatype.NodeID
		if entry.Session() != nil {
			peer = entry.Session().PeerNodeID()
		}
		s.logger.InfoContext(s.ctx, "case.session_established",
			slog.Int("session_id", int(entry.SessionID())),
			slog.Int("fabric_index", int(entry.FabricIndex())),
			slog.Uint64("node_id", uint64(peer)))
	}
	if s.onOpened != nil {
		s.onOpened(entry.SessionID())
	}
	s.save(p)
	return true
}

// save stores p's record, its session established, and gives back the id
// its resume presented — the record holding it is replaced. A record the
// store refuses leaves the presented record in place, its id claimed, so
// it resumes nothing more; the session stays established (matter.js
// CaseServer.ts:66-97 at effbe2151 logs a failing save).
func (s *caseEstablishment) save(p *pendingCASE) {
	if s.ids.testBeforeRecord != nil {
		s.ids.testBeforeRecord()
	}
	if p.hasRec {
		if err := s.ids.persistAdmitted(s.ctx, s.sessions, p.gen, p.rec); err != nil {
			if s.logger != nil {
				s.logger.Warn("case.resumption.persist_failed", slog.Any("err", err))
			}
			return
		}
	}
	s.ids.claims.release(p.presented)
}

// put records p's session as establishing. A unit still pending under
// the same id — its session closed and the id handed out again before its
// handshake's completion — ends as a failed handshake ends: its presented
// id goes back and nothing is saved (F-b25ed960-58).
func (s *caseEstablishment) put(p *pendingCASE) {
	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[datatype.SessionID]*pendingCASE{}
	}
	replaced := s.entries[p.entry.SessionID()]
	s.entries[p.entry.SessionID()] = p
	s.mu.Unlock()
	if replaced != nil && replaced != p {
		replaced.discard(&s.ids.claims)
	}
	if s.afterPut != nil {
		s.afterPut()
	}
}

// take returns, once, the session installed establishing under id with
// what its establishment saves; nil when none is.
func (s *caseEstablishment) take(id datatype.SessionID) *pendingCASE {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[id]
	delete(s.entries, id)
	return e
}

// resumptionLookup serves the CASE responder's resumption records from the
// session manager's store, each id to one resume at a time.
type resumptionLookup struct {
	// ctx is what the lookups run under: the node's lifetime without its
	// cancellation ([buildCaseAdapter]).
	ctx      context.Context //nolint:containedctx // the node's lifetime values, held by the per-exchange responder
	sessions *operational.Manager
	claims   *resumeClaims
	// logger receives a lookup the store could not answer (WB-7d).
	logger *slog.Logger
}

// ClaimResumptionID implements [sigma.ResumptionStore]: the
// id is held from the resume's acceptance until its record was replaced
// or the resume installed nothing, so concurrent copies of one Sigma1 —
// whatever their exchange or source node id — resume once (review II,
// R2-P6-sec-3320, owner decision 231).
func (l resumptionLookup) ClaimResumptionID(id []byte) (release func(), ok bool) {
	if !l.claims.claim(id) {
		return nil, false
	}
	return func() { l.claims.release(id) }, true
}

// resumeClaims are the resumption ids a resume holds
// ([resumptionLookup.ClaimResumptionID]). The zero value is ready. An id
// stays held while its resume runs. An id whose record could not be
// replaced (the persist failed) stays held for the life of the process,
// also after a later handshake replaced that peer's record: the set is
// bounded by those resumes, each one authenticated (a valid resume MIC
// over a record the store held), not by the store's records.
type resumeClaims struct {
	mu   sync.Mutex
	held map[string]struct{}
}

func (c *resumeClaims) claim(id []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, taken := c.held[string(id)]; taken {
		return false
	}
	if c.held == nil {
		c.held = make(map[string]struct{})
	}
	c.held[string(id)] = struct{}{}
	return true
}

// release gives id back; nil or an id not held is a no-op.
func (c *resumeClaims) release(id []byte) {
	if len(id) == 0 {
		return
	}
	c.mu.Lock()
	delete(c.held, string(id))
	c.mu.Unlock()
}

// GetByID implements [sigma.ResumptionStore].
func (l resumptionLookup) GetByID(resumptionID []byte) (*sigma.ResumptionRecord, error) {
	rec, err := l.sessions.LookupResumption(l.ctx, resumptionID)
	if err != nil {
		// The sigma responder reads any error as no record and answers
		// with a full CASE; a store that could not answer is logged first
		// (WB-7d, BD-Matter-ResumptionLookupError).
		if !errors.Is(err, store.ErrResumptionNotFound) && l.logger != nil {
			l.logger.Warn("case.resumption.lookup_failed", slog.String("role", "responder"), slog.Any("err", err))
		}
		return nil, err
	}
	return &sigma.ResumptionRecord{
		SharedSecret: rec.SharedSecret,
		ResumptionID: rec.ResumptionID,
		FabricIndex:  rec.FabricIndex,
		PeerNodeID:   rec.PeerNodeID,
		PeerCATs:     rec.CASEAuthTags,
	}, nil
}

// rejectingVerifier stands in before the first fabric exists. It fails every
// peer certificate with a message that names the actual cause, rather than
// letting a random ephemeral key surface as an opaque crypto error.
type rejectingVerifier struct{}

// Verify implements [sigma.PeerVerifier].
func (rejectingVerifier) Verify(_, _ []byte) (sigma.PeerIdentity, error) {
	return sigma.PeerIdentity{}, errors.New("node: no fabric installed yet: commission the bridge before opening a CASE session")
}

// handshakeAdapterTTL is how long an idle PASE or CASE handshake adapter
// lives before the reaper drops it; handshakeReapInterval is how often the
// reaper looks, a quarter of the TTL as the providers' StartReaper
// recommends (bridge.PerExchangePaseProvider.StartReaper). Named so the
// three reaper calls cannot swap the two durations (review II,
// R2-P5-apinode-16).
const (
	handshakeAdapterTTL   = time.Minute
	handshakeReapInterval = handshakeAdapterTTL / 4
)

// caseAdapterTTL is the CASE provider's reaper TTL: a backstop, never the
// end of a handshake. The bridge ends a CASE handshake and its adapter by
// the handshake's own events, at the latest the bridge's own bound after
// the Sigma1 that began it ([bridge.Bridge.CaseHandshakeLifetime]); the
// TTL lies one reap interval above that bound, so the reaper takes only
// adapters no event ends — one whose Sigma1 is still judged, one a host
// keeps without its bridge — and it is never below the PASE adapters' TTL.
func caseAdapterTTL(br *Bridge) time.Duration {
	if br == nil {
		return handshakeAdapterTTL
	}
	return max(handshakeAdapterTTL, br.CaseHandshakeLifetime()+handshakeReapInterval)
}

// wireSupersession hands a newer CASE session of the same subscriber the
// subscriptions of the sessions it supersedes, before the eviction its
// establishment causes closes any of them (matter.js
// packages/protocol/src/session/SessionManager.ts:750-769,
// packages/node/src/node/server/ServerSubscription.ts:819-834 at effbe2151).
// The bridge's method closes what it moved onto a newer session already
// closed (bridge.Bridge.SessionSuperseded).
func wireSupersession(sessions *operational.Manager, br *Bridge) {
	sessions.SetOnSessionSuperseded(br.SessionSuperseded)
}
