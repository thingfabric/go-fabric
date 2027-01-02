// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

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
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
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
	// Fabric.ts:403-408 at 2fc8945be, `keySets.allKeysForId(0)`; chip
	// CASESession.cpp:1009-1038 at 043d5633 tries every IPK epoch key)
	// and addNOCIPK. identity.IPK is the current one among them
	// (ipkCandidates).
	ipks [][16]byte
	// keysUnread: key set 0 was not read, and ipks holds addNOCIPK alone.
	keysUnread bool
	// gen is the load that installed the identity, one more for every
	// load ([caseIdentities.load]: AddNOC, UpdateNOC, a start); a key set
	// rotation keeps it. A handshake admits its session only under the
	// generation it began with.
	gen uint64
}

// peerVerifier is the verifier rooted at a fabric's trust anchor: built
// from the root certificate when the fabric row holds it, so a root-signed
// NOC's authorityKeyIdentifier is checked against the root's
// subjectKeyIdentifier (matter.js Noc.ts:174-188 at 2fc8945be); from the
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
// which Apple's home hub was observed to do about 15 s after a pair
// (OpenCCU-Loom, notes/contributor/apple-pair-test-guide.md §1) — and then
// signs Sigma2 under the wrong fabric's NOC for every reconnect of the first.
type caseIdentities struct {
	// claims hands each resumption id to one resume at a time
	// ([resumeClaims]).
	claims resumeClaims
	// recordTurns orders the writes of a peer's resumption record by its
	// handshakes ([caseIdentities.persistAdmitted]).
	recordTurns recordTurns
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
	// last.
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
	// moves counts the loads and the forgets, so a read that one of them
	// overtook is not installed ([caseIdentities.loadMissing]).
	moves uint64
	// unswept are the fabrics whose resumption records are to be removed, because an
	// update replaced the identity they were made under, with the last mark
	// ([caseIdentities.markRecords]): none of their records is resumed from. sweeps
	// counts the marks.
	unswept map[datatype.FabricIndex]uint64
	sweeps  uint64
	// oweKeys is told of a fabric whose identity is in force without its key set 0,
	// because the store did not return it. Nil in tests that build no node.
	oweKeys func(fabricIndex datatype.FabricIndex)
	// oweSweep is told of a fabric whose record of a replaced identity the store did
	// not remove. Nil in tests that build no node.
	oweSweep func(fabricIndex datatype.FabricIndex, err error)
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
// salts on the AddNOC IPK alone, CaseServer.ts:248-291 at 2fc8945be —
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
// addNOCIPK, which matter.js seeds key set 0 with (FabricGroups.ts:43-58)
// and which stays a candidate so an initiator on the AddNOC key is
// answered whatever the group state. unread reports that the store did not return key
// set 0, and addNOCIPK stands alone. The current key is matter.js
// Fabric.currentDestinationIdFor's (Fabric.ts:395-397: the second-newest
// of three, else the only one), the AddNOC key without key set 0.
func (c *caseIdentities) ipkCandidates(ctx context.Context, fabricIndex datatype.FabricIndex, addNOCIPK [16]byte) (current [16]byte, ipks [][16]byte, unread bool) {
	current = addNOCIPK
	if c.groups == nil {
		return current, [][16]byte{addNOCIPK}, false
	}
	keys, err := c.groups.IPKKeys(ctx, fabricIndex)
	if err != nil {
		c.logger.WarnContext(ctx, "case.identity.ipk_keys_failed", slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", err))
		unread = !errors.Is(err, groups.ErrNoFabric)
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
	return current, ipks, unread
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
	if unread := c.readIPK(ctx, fabricIndex); unread {
		c.keysOwed(fabricIndex)
	}
}

// keysOwed tells the node that fabricIndex's key set 0 is still to be read.
func (c *caseIdentities) keysOwed(fabricIndex datatype.FabricIndex) {
	if c.oweKeys != nil {
		c.oweKeys(fabricIndex)
	}
}

// readIPK is [caseIdentities.refreshIPK]; unread reports that the store did not
// return the key set.
func (c *caseIdentities) readIPK(ctx context.Context, fabricIndex datatype.FabricIndex) (unread bool) {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	c.mu.RLock()
	f, ok := c.byIdx[fabricIndex]
	c.mu.RUnlock()
	if !ok || f.identity == nil {
		return false
	}
	current, ipks, unread := c.ipkCandidates(ctx, fabricIndex, f.addNOCIPK)
	if c.testAfterCandidates != nil {
		c.testAfterCandidates()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byIdx[fabricIndex] != f {
		return unread
	}
	if current == f.identity.IPK && slices.Equal(ipks, f.ipks) {
		return unread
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
	return unread
}

// ResolveFabricIndex is the identity of a fabric by its index: a resumed
// session answers as the fabric its resumption record names, not as the
// most recently installed one. Without it a controller resuming on fabric
// 1 after fabric 2 was installed got a session on fabric 2, and every
// access check failed (TC-ACL-2.10 after the reboot).
func (c *caseIdentities) ResolveFabricIndex(fabricIndex datatype.FabricIndex) (*sigma.Identity, sigma.PeerVerifier, bool) { //nolint:unparam // sigma.IdentityResolver's signature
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
// refuses the install ([handshakeStake.of]).
type handshakeResolver struct {
	ids  *caseIdentities
	held *handshakeStake
}

var _ sigma.IdentityResolver = handshakeResolver{}

// CommitResolution implements [sigma.IdentityResolver]: the
// Sigma1 the last resolution served was accepted, so the handshake answers
// under that resolution now. A resolution for a Sigma1 the responder
// refused after resolving it is never committed.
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
	c.moves++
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
// end it. Ahead of matter.js
// (BD-Matter-CASE-RemovedFabricRefusedAtCompletion): its CaseServer
// resolves the fabric while it answers Sigma1
// (packages/protocol/src/session/case/CaseServer.ts:246 at 2fc8945be),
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
// 043d5633).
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
		// session or another handshake's stake.
		sessions.CloseEntry(entry)
		return nil, err
	}
	return entry, nil
}

// persistAdmitted stores rec, the resumption record of a session admitted
// under load gen (0: any) of its fabric's identity, and checks the
// admission once more after the store: an UpdateNOC whose identity load
// and RemoveResumptionsByFabric both ran between the admit and the store
// would leave a record made under the replaced NOC, which
// [caseIdentities.dropIfReplaced] removes again. A record whose turn is older than
// that of the peer's stored one is left out: the messages of two handshakes are
// handled concurrently, and the later record is the one the peer resumes from. A
// nil turn stores rec whatever the order.
// matter.js deletes a fabric's records when it replaces the fabric
// (packages/protocol/src/common/FailsafeContext.ts:171-174 at 2fc8945be);
// the update's own sweep (node.fabricUpdated) closes the session. The
// error is the store's.
func (c *caseIdentities) persistAdmitted(ctx context.Context, gen uint64, turn *recordTurn, rec store.ResumptionRecord) error {
	if c.resumptions == nil {
		return nil
	}
	return turn.take(func() error {
		if err := c.resumptions.UpsertResumption(ctx, rec); err != nil {
			return err
		}
		c.dropIfReplaced(ctx, gen, rec)
		return nil
	})
}

// recordTurns numbers the handshakes that will store a resumption record, and
// remembers of a peer with such a handshake which of them stored last. The zero value
// is ready. It holds the peers of handshakes in progress alone.
type recordTurns struct {
	mu    sync.Mutex
	last  uint64
	peers map[recordPeer]*peerTurns
}

// recordPeer names a resumption record in the store.
type recordPeer struct {
	fabricIndex datatype.FabricIndex
	nodeID      datatype.NodeID
}

// peerTurns is one peer's part of [recordTurns].
type peerTurns struct {
	// open counts the turns not ended, under recordTurns.mu.
	open int
	// mu is held over a write; stored is the newest turn that wrote.
	mu     sync.Mutex
	stored uint64
}

// recordTurn is a handshake's place among those of its peer. The responder takes it at
// the session's install: before the Success of a full handshake or the Sigma2_Resume
// goes out, so before the peer can end the handshake and begin its next one. The
// initiator takes it once its handshake ended, which orders its own handshakes; against
// one the peer began with this node meanwhile the order is that of this node's
// scheduling, not the peer's, and a mismatch costs one full CASE. A nil turn has no
// place (BD-Matter-CASE-ResumptionRecordInHandshakeOrder).
type recordTurn struct {
	turns *recordTurns
	key   recordPeer
	peer  *peerTurns
	seq   uint64
}

// begin gives a handshake of the peer its turn, which [recordTurn.end] gives back.
func (r *recordTurns) begin(fabricIndex datatype.FabricIndex, nodeID datatype.NodeID) *recordTurn {
	key := recordPeer{fabricIndex: fabricIndex, nodeID: nodeID}
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.peers[key]
	if p == nil {
		if r.peers == nil {
			r.peers = map[recordPeer]*peerTurns{}
		}
		p = &peerTurns{}
		r.peers[key] = p
	}
	p.open++
	r.last++
	return &recordTurn{turns: r, key: key, peer: p, seq: r.last}
}

// take runs write unless a later handshake of the peer has written; one whose write
// failed has not.
func (t *recordTurn) take(write func() error) error {
	if t == nil {
		return write()
	}
	t.peer.mu.Lock()
	defer t.peer.mu.Unlock()
	if t.seq < t.peer.stored {
		return nil
	}
	if err := write(); err != nil {
		return err
	}
	t.peer.stored = t.seq
	return nil
}

// end gives the turn back. It is called once per turn.
func (t *recordTurn) end() {
	if t == nil {
		return
	}
	t.turns.mu.Lock()
	defer t.turns.mu.Unlock()
	t.peer.open--
	if t.peer.open == 0 {
		delete(t.turns.peers, t.key)
	}
}

// markRecords has none of fabricIndex's stored resumption records resumed from, by
// any of the node's handshakes, until a [caseIdentities.sweepRecords] that began
// later has removed them. It returns the mark.
func (c *caseIdentities) markRecords(fabricIndex datatype.FabricIndex) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unswept == nil {
		c.unswept = map[datatype.FabricIndex]uint64{}
	}
	c.sweeps++
	c.unswept[fabricIndex] = c.sweeps
	return c.sweeps
}

// sweepRecords removes the resumption records of a fabric whose identity an update
// replaced: the store's write of the update took those it found, and a handshake
// that ended since may have left one. Until the store has removed them, none is
// resumed from.
func (c *caseIdentities) sweepRecords(ctx context.Context, st store.Resumption, fabricIndex datatype.FabricIndex) error {
	mark := c.markRecords(fabricIndex)
	if err := st.RemoveResumptionsByFabric(ctx, fabricIndex); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unswept[fabricIndex] == mark { // else a later sweep has to see to it
		delete(c.unswept, fabricIndex)
	}
	return nil
}

// recordsStale reports whether fabricIndex's resumption records may be those of an
// identity an update replaced ([caseIdentities.markRecords]).
func (c *caseIdentities) recordsStale(fabricIndex datatype.FabricIndex) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, stale := c.unswept[fabricIndex]
	return stale
}

// currentRecords is st without the records that are not resumed from
// ([caseIdentities.recordsStale]): what each of the node's handshakes looks its
// record up in, the CASE responder's, the initiator's and the client stack's.
func (c *caseIdentities) currentRecords(st store.Resumption) store.Resumption {
	return currentRecords{Resumption: st, stale: c.recordsStale}
}

type currentRecords struct {
	store.Resumption
	stale func(fabricIndex datatype.FabricIndex) bool
}

func (r currentRecords) GetResumptionByID(ctx context.Context, resumptionID []byte) (store.ResumptionRecord, error) {
	return r.current(r.Resumption.GetResumptionByID(ctx, resumptionID))
}

func (r currentRecords) GetResumptionByPeer(ctx context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (store.ResumptionRecord, error) {
	return r.current(r.Resumption.GetResumptionByPeer(ctx, fabricIndex, peerNodeID))
}

// current is the store's answer, asked for the mark after the read: a record read
// before an update is none once the update has begun.
func (r currentRecords) current(rec store.ResumptionRecord, err error) (store.ResumptionRecord, error) {
	if err == nil && r.stale(rec.FabricIndex) {
		return store.ResumptionRecord{}, store.ErrResumptionNotFound
	}
	return rec, err
}

// dropIfReplaced removes rec from the store when its handshake's identity
// (load gen of rec's fabric) is no longer admissible — only while the
// peer's record is still rec: a later handshake's record stays. Where the store
// does not do it, the fabric's records are marked and the sweep is owed again.
func (c *caseIdentities) dropIfReplaced(ctx context.Context, gen uint64, rec store.ResumptionRecord) {
	if c.resumptions == nil || c.admissible(rec.FabricIndex, gen) == nil {
		return
	}
	cur, err := c.resumptions.GetResumptionByPeer(ctx, rec.FabricIndex, rec.PeerNodeID)
	if errors.Is(err, store.ErrResumptionNotFound) || err == nil && !bytes.Equal(cur.ResumptionID, rec.ResumptionID) {
		return
	}
	if err == nil {
		_, err = c.resumptions.RemoveResumption(ctx, rec.FabricIndex, rec.PeerNodeID)
	}
	if err != nil {
		c.markRecords(rec.FabricIndex)
		c.logger.WarnContext(ctx, "case.resumption.remove_failed", slog.Int("fabric_index", int(rec.FabricIndex)), slog.Any("err", err))
		if c.oweSweep != nil {
			c.oweSweep(rec.FabricIndex, err)
		}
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
	entry, err := c.read(ctx, st, fabricIndex)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.installLocked(ctx, fabricIndex, entry)
	c.mu.Unlock()
	if entry.keysUnread {
		c.keysOwed(fabricIndex)
	}
	return nil
}

// loadMissing is load for a fabric the node holds no identity of: one that is
// loaded already stays, and what an AddNOC, an UpdateNOC or a removal overtook
// while it was read is not installed over what they left.
func (c *caseIdentities) loadMissing(ctx context.Context, st fabricIdentities, fabricIndex datatype.FabricIndex) error {
	c.mu.RLock()
	_, loaded := c.byIdx[fabricIndex]
	moves := c.moves
	c.mu.RUnlock()
	if loaded {
		return nil
	}
	entry, err := c.read(ctx, st, fabricIndex)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.moves != moves {
		c.mu.Unlock()
		return &fabricReadError{err: fmt.Errorf("%w: fabric %d", errIdentityMoved, fabricIndex)}
	}
	c.installLocked(ctx, fabricIndex, entry)
	c.mu.Unlock()
	if entry.keysUnread {
		c.keysOwed(fabricIndex)
	}
	return nil
}

// installLocked puts entry, just read, in force. c.mu is held.
func (c *caseIdentities) installLocked(ctx context.Context, fabricIndex datatype.FabricIndex, entry *caseFabric) {
	c.moves++
	c.loads++
	entry.gen = c.loads
	c.byIdx[fabricIndex] = entry
	c.latest = entry
	c.logger.InfoContext(ctx, "case.identity.loaded",
		slog.Int("fabric_index", int(fabricIndex)),
		slog.Uint64("fabric_id", uint64(entry.identity.FabricID)),
		slog.Uint64("node_id", uint64(entry.identity.NodeID)))
}

// read builds the identity load installs. A store that did not return a row is a
// [fabricReadError].
func (c *caseIdentities) read(ctx context.Context, st fabricIdentities, fabricIndex datatype.FabricIndex) (*caseFabric, error) {
	fabric, err := st.GetFabric(ctx, fabricIndex)
	if err != nil {
		return nil, readOfFabric(fmt.Errorf("get fabric %d: %w", fabricIndex, err))
	}
	identity, err := st.GetIdentity(ctx, fabricIndex)
	if err != nil {
		return nil, readOfFabric(fmt.Errorf("get identity %d: %w", fabricIndex, err))
	}
	var signer crypto.Signer
	if c.keys != nil {
		if !c.keys.Has(ctx, fabricIndex) {
			return nil, fmt.Errorf("operational key %d: %w", fabricIndex, contract.ErrKeystoreFabric)
		}
		signer = c.keys.Signer(fabricIndex)
		// The key that signs must be the one the NOC certifies: a keystore
		// whose active key is another — a crash between the store's commit
		// and the keystore's, or a host keystore out of step — loads no
		// identity, rather than one whose every Sigma2 the peer refuses.
		if err := signerMatchesNOC(signer, identity.NOC); err != nil {
			return nil, fmt.Errorf("operational key %d: %w", fabricIndex, err)
		}
	}
	verifier, err := peerVerifier(fabric.RootCert, fabric.RootPublicKey)
	if err != nil {
		return nil, fmt.Errorf("peer verifier %d: %w", fabricIndex, err)
	}
	// The stored IPK is the raw AddNOC.IPKValue; the handshake keys on the
	// derived operational one — the current key of key set 0 once it is
	// rotated (ipkCandidates).
	addNOCIPK, err := sigma.DeriveOperationalIPK(identity.IPK, fabric.CompressedID)
	if err != nil {
		return nil, fmt.Errorf("operational ipk %d: %w", fabricIndex, err)
	}
	opIPK, ipks, unread := c.ipkCandidates(ctx, fabricIndex, addNOCIPK)

	return &caseFabric{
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
		keysUnread:    unread,
	}, nil
}

// errSignerNotNOCKey is a keystore whose active key for a fabric is not
// the key the fabric's NOC certifies.
var errSignerNotNOCKey = errors.New("node: the keystore's key is not the key the NOC certifies")

// signerMatchesNOC reports whether signer's public key is the NOC's.
// A host keystore's nil signer, or one without a public key, matches no
// NOC. A nil *ecdsa.PrivateKey is a nil signer too: it is not a nil
// interface, and its Public would dereference the nil key (as
// secure/sigma's checkSigner).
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
// responderSessionParams): bridge.DefaultSessionParameters of the node's
// Matter version with the TCP
// roles the node serves — tcpServer for incoming, tcpClient for outgoing
// — so a peer learns them during the handshake and may open TCP to us,
// and a bitmap of 0 when TCP is off. Mirrors matter.js
// packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:204-210
// at 2fc8945be (`sessions.sessionParameters = {supportedTransports:
// {tcpClient: tcpConfig.outgoing, tcpServer: tcpConfig.incoming}, …}`
// whatever the roles); the size bound is
// sessionparams.DefaultMaxTCPMessageSize (bridge.SessionParametersFor).
//
// maxPathsPerInvoke, when non-zero, replaces the default MaxPathsPerInvoke:
// the session parameters state the node's own (SessionManager
// sessionParameters carry basicInformation.maxPathsPerInvoke).
//
// intervals are the node's MRP intervals ([Config.Sessions]); nil is the
// defaults (ServerNetworkRuntime.ts:366 spreads sessions.intervals).
func responderSessionParams(version *schema.VersionProfile, tcp bridge.TCPConfig, maxPathsPerInvoke uint16, intervals *SessionIntervals) *sessionparams.Parameters {
	var transports uint16
	if tcp.Incoming {
		transports |= sessionparams.TransportTCPServer
	}
	if tcp.Outgoing {
		transports |= sessionparams.TransportTCPClient
	}
	p := bridge.SessionParametersFor(version, transports, 0)
	if maxPathsPerInvoke != 0 {
		p.MaxPathsPerInvoke = maxPathsPerInvoke
	}
	resolvedSessions(intervals).Apply(&p)
	return &p
}

// wireSecurity attaches everything between an inbound datagram and a served
// Interaction Model request: session lookup, MRP acknowledgement,
// subscriptions and CASE. PASE comes with the commissioning window
// (window_acceptor.go). life is the node's lifetime.
func wireSecurity(
	life context.Context,
	version *schema.VersionProfile,
	br *Bridge,
	st StorePort,
	ids *caseIdentities,
	responderParams *sessionparams.Parameters,
	limits Limits,
	logger *slog.Logger,
	events *sessionEvents,
) (*security, error) {
	sessions := operational.NewManager()
	sessions.SetClock(br.Clock())

	lookup := bridge.NewOperationalSessionLookup(sessions)
	// The required ports are attached before Start, which fixes them; an
	// attach error here is a facade defect, not a host's.
	var attachErrs []error
	attachErrs = append(attachErrs,
		br.AttachSessionLookup(lookup),
		br.AttachAckTracker(mrp.NewAckTracker(mrp.DefaultStandaloneAckDelay)))

	// The attach installs the bridge's report sender: every report of
	// the manager goes out through it.
	subs := subscription.NewManager(limits.subscriptionConfig(version, br.Clock()), logger)
	attachErrs = append(attachErrs, br.AttachSubscriptionManager(subs)) //nolint:contextcheck // a report runs under the subscription's own lifetime
	// Three close observers, run in the order they are registered: the
	// session's subscriptions fall with it; then the bridge forgets its
	// route — closing a TCP connection whose last session it was — which
	// AttachSessionRegistry registers (bridge.SessionClosed); then the
	// node's session events.
	sessions.OnSessionClose(subs.CloseSession)
	wireSupersession(sessions, br)
	subs.OnSessionSubscriptionsChanged(events.subscriptionsChanged)
	attachErrs = append(attachErrs, br.AttachSessionRegistry(sessions))
	sessions.OnSessionClose(events.closed)

	// CASE, one adapter per exchange, as PASE has (window_acceptor.go). A single responder lands in `Finished`
	// after the first Sigma3 and rejects every later Sigma1.
	caseProvider := bridge.NewPerExchangeCaseProvider(func() *bridge.CaseAdapter { //nolint:contextcheck // the adapter outlives this call; its callbacks run per handshake
		adapter, err := buildCaseAdapter(life, sessions, ids, responderParams, logger, events.opened)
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
	br.AttachCaseInitiatorProvider(caseInitiatorProvider(ids.currentRecords(st), sessions, ids, logger, events.opened))

	if err := errors.Join(attachErrs...); err != nil {
		return nil, fmt.Errorf("node: security ports: %w", err)
	}
	return &security{sessions: sessions, lookup: lookup, subs: subs, casep: caseProvider, br: br, responderParams: responderParams}, nil
}

// start runs the subscription engine and the session and CASE reapers
// until ctx — the node's lifetime — ends or [Node.Stop] stops
// them. [Node.Start] calls it, so [New] starts none of them (ADR 0026
// principle 5).
func (s *security) start(ctx context.Context) {
	s.subs.Start(ctx)
	s.sessions.StartReaper(ctx, operational.SessionIdleTimeout, time.Minute)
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
			// as without a record (BD-Matter-ResumptionLookupError).
			logger.WarnContext(ctx, "case.resumption.lookup_failed", slog.String("role", "initiator"), slog.Int("fabric_index", int(fabricIndex)), slog.Any("err", rerr))
		}
		if rerr == nil {
			resumption = sigmaResumption(rec)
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
				turn := ids.recordTurns.begin(fabricIndex, res.PeerNodeID)
				defer turn.end()
				entry, err := ids.admitSessionAt(sessions, fabricIndex, gen, func() (*operational.Entry, error) {
					// The install takes the stake, not the bare id: a stake an
					// allocation at a full table took over installs nothing
					// (operational.ErrStakeLost). The responder's SessionParameters, when
					// sent, are recorded on the entry before it enters the table; known
					// fills what its answer leaves out
					// (operational.Manager.OpenFromSigmaAsInitiator) — the bridge decides
					// it: the record on a resumption, the composed record → TXT timing
					// after a Sigma2 without SessionParameters, nothing after one with
					// them.
					return sessions.OpenFromSigmaAsInitiator(stake, operational.CASESession{FabricIndex: fabricIndex, LocalNodeID: localNodeID, PeerNodeID: res.PeerNodeID, PeerSessionID: res.PeerSessionID, PeerCATs: res.PeerCATs, Keys: res.Keys, PeerParameters: res.PeerSessionParams, KnownParameters: known})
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
				// subscriber could then fill (BD-Matter-ResumptionRecordsPerFabric).
				rec := storedResumption(sigma.ResumptionRecord{
					FabricIndex: fabricIndex, PeerNodeID: res.PeerNodeID, ResumptionID: res.ResumptionID,
					SharedSecret: res.SharedSecret, PeerCATs: res.PeerCATs,
				}, initiatorRecordParameters(res, recordParams, known))
				if err := ids.persistAdmitted(ctx, gen, turn, rec); err != nil {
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
// at 2fc8945be): `{...exchange.session.parameters,
// ...(responderSessionParams ?? {})}` (:252-255) after the unsecured
// session's intervals were replaced by the Sigma2's (:246-248); and it
// keeps the last report when a session reported nothing
// (peer/PeerDescriptor.ts:147-149).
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

// buildPaseAdapterFromContext wires one PASE exchange end to end: PBKDF
// parameters out, SPAKE2+ verifier in, and on success an operational session
// registered under the pre-allocated id with the attestation challenge handed
// to OperationalCredentials. The session id has to be allocated before the
// adapter is built: it rides out in PBKDFParamResponse and the commissioner
// echoes it on every later datagram, so a bridge that announces one id and
// registers the session under another drops everything the commissioner sends
// after Pake3.
//
// life is the node's lifetime, under which the PASE auto-armed fail-safe's
// expiry watcher runs (cluster/core GeneralCommissioning
// watchFailSafeExpiry): [Node.Stop] cancels it, so a stopped node leaves
// no watcher behind.
func buildPaseAdapterFromContext(life context.Context, sessions *operational.Manager, root *RootClusters, vc *spake2.VerifierContext, salt []byte, iterations int, responderParams *sessionparams.Parameters) (*bridge.PaseAdapter, error) {
	stake, err := sessions.AllocateStake()
	if err != nil {
		return nil, fmt.Errorf("allocate PASE session id: %w", err)
	}
	install := func(est bridge.PaseEstablished) error {
		// Ke has served once the session's keys are derived from it, and
		// this is the only copy outside the handshake's verifier
		// (bridge.PaseEstablished): overwritten on every way out.
		// Best effort, within Go's limits (secure/sigma/zero.go);
		// connectedhomeip clears the same
		// (src/crypto/CHIPCryptoPALOpenSSL.cpp:1151-1152 at 043d5633,
		// `ClearSecretData(Kae)`).
		defer clear(est.SharedSecret)
		// PASE predates the fabric, so both node ids are zero.
		// The install takes the stake, not the bare id: a stake an
		// allocation at a full table took over installs nothing
		// (operational.ErrStakeLost).
		//
		// The commissioner's SessionParameters size the session's
		// retransmissions and name its transports — matter.js
		// PaseServer.ts:201 at 2fc8945be `reportedSessionParameters:
		// initiatorSessionParams`. They are recorded on the entry before it
		// enters the table, as matter.js fixes them in the session's
		// constructor (NodeSession.ts:112, Session.ts:103) before it
		// registers the session (NodeSession.ts:170-172).
		entry, err := sessions.OpenFromPase(stake, operational.PASESession{PeerSessionID: est.PeerSessionID, SharedSecret: est.SharedSecret, PeerParameters: est.PeerParameters})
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
		// 043d5633, MarkForEviction and HandleFailedAttempt).
		if err := root.failSafe.ArmOnPaseSession(life, stake.ID); err != nil {
			sessions.CloseEntry(entry)
			return fmt.Errorf("node: the PASE session's fail-safe: %w", err)
		}
		return nil
	}
	return bridge.NewPaseAdapter(bridge.PaseConfig{
		Verifier: func(transcript []byte) *spake2.Verifier {
			return spake2.NewVerifier(vc, nil, nil, transcript)
		},
		Iterations: uint32(iterations), //nolint:gosec // NewVerifierContext / the window's command validation bound the iteration count
		Salt:       salt,
		SessionID:  stake.ID,
		// Our own, the TCP roles included (PaseServer.ts:158 at 2fc8945be);
		// nil keeps the adapter's defaults.
		SessionParameters: responderParams,
		OnEstablished:     install,
		// This handshake's stake only: a live session and another
		// handshake's stake stay.
		OnUnfinished: func(datatype.SessionID) { sessions.ReleaseStake(stake) },
	}), nil
}

// handshakeStake is the session id stake one CASE responder handshake
// holds: the id it announces, staked anew when the handshake starts over.
// Only this stake is ever released, never whatever holds its id now.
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
// before, if any ([sigma.ResponderConfig.RenewSessionID]).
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
// fabric's — no UpdateNOC replaced it since; otherwise the zero Stake,
// which every install refuses ([operational.ErrStakeLost]).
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
// session.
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
	// close the least recently active session at a full table. The
	// responder is built without an id and takes it from the renewer
	// ([sigma.ResponderConfig.RenewSessionID]).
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

	// Session resumption as the responder (Matter §4.13.2.4): a Sigma1
	// presenting a resumption id this node issued resumes with
	// Sigma2_Resume instead of a full handshake. matter.js CaseServer looks
	// the record up in SessionManager and saves a fresh one for every
	// session that became established: after the initiator's success
	// report on a resume, after the Success's send on a full handshake
	// (packages/protocol/src/session/case/CaseServer.ts:213-226, :339-367
	// at 2fc8945be). Here the record is built at the install and saved at
	// the handshake's completion ([caseEstablishment.complete]); TC-SC-3.2
	// checks the resume.
	storeCtx := context.WithoutCancel(life)
	var resumption sigma.ResumptionStore
	if ids.resumptions != nil {
		resumption = ids.lookup(storeCtx)
	}

	// The session is installed establishing; the bridge reports its
	// handshake's end ([caseEstablishment]).
	establishing := newCaseEstablishment(storeCtx, sessions, ids, logger, onOpened)
	install := func(est sigma.Established) (err error) {
		// Everything is taken from the session the handshake step built
		// (est) rather than captured at factory time — the destination
		// resolver may have landed on a different fabric than the one
		// seeded above, and the session id may have been renewed — and
		// rather than read back off the responder, which a Sigma1 landing
		// meanwhile renews: a session would carry one handshake's keys
		// under another's identity.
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
		var presented *resumeClaim
		if est.Resume.Resumed {
			presented = ids.claims.holder(est.Resume.PresentedResumptionID)
		}
		// Whatever host code panics below, a store or a logger, the session it
		// leaves is none of the host's: nobody would report its handshake's end.
		// Cleared here, as after a refusal, and the panic goes on.
		var opened *operational.Entry
		var pending *pendingCASE
		done := false
		defer func() {
			if !done && err == nil {
				establishing.abandon(pending, presented, opened)
				held.release(effectiveID)
			}
		}()
		// The initiator's Sigma1 SessionParameters size the session's
		// retransmissions and name its transports (matter.js
		// CaseServer.ts:334 at 2fc8945be, :196 on resumption, →
		// NodeSession.ts:112 → Session.ts:103); they are recorded on the
		// entry before it enters the table, as matter.js registers the
		// session only after its constructor (NodeSession.ts:170-172).
		var peerParams *sessionparams.Parameters
		if est.PeerSessionParamsOK {
			p := est.PeerSessionParams
			peerParams = &p
		}
		// Admitted under the load the handshake answered under: an update
		// that lands after the stake was taken refuses the install.
		gen := held.genOf(fabricIndex)
		entry, openErr := ids.admitSessionAt(sessions, fabricIndex, gen, func() (*operational.Entry, error) {
			// The install takes this handshake's stake, not the bare id:
			// a stake an allocation at a full table took over installs
			// nothing (operational.ErrStakeLost).
			stake := held.of(effectiveID)
			if ids.testAfterStake != nil {
				ids.testAfterStake()
			}
			// Establishing: the pickers, the listing and the per-peer cap
			// leave it out until the adapter reports the handshake
			// completed ([caseEstablishment.complete]).
			var err error
			opened, err = sessions.OpenEstablishing(stake, operational.CASESession{FabricIndex: fabricIndex, LocalNodeID: localNodeID, PeerNodeID: peerNodeID, PeerSessionID: peerSessionID, PeerCATs: peerCATs, Keys: keys, PeerParameters: peerParams})
			return opened, err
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
		pending = &pendingCASE{entry: entry, gen: gen, presented: presented}
		if id, secret := est.ResumptionID, est.SharedSecret; len(id) == 16 && len(secret) > 0 {
			// With the initiator's session parameters, as a CASE client
			// that resumes from the same record keeps them. A resumed session keeps
			// the parameters of the record it resumed from, the id alone renewed —
			// matter.js re-saves the old record with the new id (CaseServer.ts:223,
			// :226 at 2fc8945be).
			params := est.PeerSessionParams
			if est.Resume.Resumed {
				if prev, err := ids.resumptions.GetResumptionByID(storeCtx, est.Resume.PresentedResumptionID); err == nil {
					params = prev.SessionParameters
				}
			}
			pending.rec = storedResumption(sigma.ResumptionRecord{
				FabricIndex: fabricIndex, PeerNodeID: peerNodeID, ResumptionID: id,
				SharedSecret: secret, PeerCATs: peerCATs,
			}, params)
			pending.hasRec = true
			pending.turn = ids.recordTurns.begin(fabricIndex, peerNodeID)
		}
		establishing.put(pending)
		// Installed, not yet established: the bridge's report of the
		// completed handshake establishes it, and case.session_established
		// is logged there (caseEstablishment.complete).
		logger.Debug("case.session_establishing",
			slog.Int("session_id", int(entry.SessionID())),
			slog.Int("fabric_index", int(fabricIndex)),
			slog.Uint64("node_id", uint64(peerNodeID)))
		done = true
		return nil
	}
	return bridge.NewCaseAdapter(bridge.CaseConfig{
		Responder: sigma.ResponderConfig{
			Identity: identity, Verifier: verifier,
			Resolver: handshakeResolver{ids: ids, held: held},
			// The handshake's id, staked when its Sigma1 is accepted; a
			// second Sigma1 on the same exchange, which Apple Home was seen to
			// send (OpenCCU-Loom's CHANGELOG, 0.59.1), must not reuse the first
			// session's slot.
			RenewSessionID: held.renew,
			// Our own ride in Sigma2 (CaseServer.ts:280 at 2fc8945be); nil
			// leaves the adapter's defaults.
			SessionParameters: responderParams,
			Resumption:        resumption,
		},
		OnEstablished: install,
		OnCompletion:  establishing.complete,
		// This handshake's stake only: a live session and another
		// handshake's stake stay.
		OnUnfinished: held.release,
	}), nil
}

// caseEstablishment holds the sessions one CASE adapter installed
// establishing, by id, until the bridge reports their handshake completed
// — a new session at its Success's first transmission, a resumed one at
// the initiator's Success — or failed ([caseEstablishment.complete]).
// Until then no picker returns a session and the per-peer cap leaves it
// out; the host learns of it (onOpened) once it is established, as
// matter.js's SessionsBehavior and DeviceAdvertiser observe the
// established set (packages/node/src/behavior/system/sessions/SessionsBehavior.ts:51-53,
// packages/protocol/src/protocol/DeviceAdvertiser.ts:123; the set:
// packages/protocol/src/session/SessionManager.ts:391-393, :1274-1292;
// case/CaseServer.ts:186-219, :324-354 at 2fc8945be). A resumed session
// waiting for the initiator's Success has a deadline; at its expiry the
// bridge reports the handshake failed ([bridge.CaseAdapter], the resume's
// wait). The resumption record built at the install is saved once the
// session is established, and never for one that is not
// ([caseEstablishment.complete]). An entry is the installed
// session itself, so the completion or the close reaches that session and
// never another one that holds its id by then.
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
// its turn among the peer's records, the identity load gen the handshake
// answered under, and the resumption id a resume presented, claimed until
// the record is replaced or the resume ends without a session
// ([resumeClaims]).
type pendingCASE struct {
	entry     *operational.Entry
	rec       store.ResumptionRecord
	hasRec    bool
	turn      *recordTurn
	gen       uint64
	presented *resumeClaim
	// put: entries held it. Its install's goroutine alone reads and writes it.
	put bool
}

// discard ends p without a save: the presented id goes back, the record's
// copy of the shared secret is cleared.
func (p *pendingCASE) discard(claims *resumeClaims) {
	claims.release(p.presented)
	p.turn.end()
	clear(p.rec.SharedSecret)
}

// newCaseEstablishment is the bookkeeping of one adapter's sessions; its
// complete is the adapter's completion hook ([bridge.CaseConfig.OnCompletion]).
func newCaseEstablishment(ctx context.Context, sessions *operational.Manager, ids *caseIdentities, logger *slog.Logger, onOpened func(sessionID datatype.SessionID)) *caseEstablishment {
	e := &caseEstablishment{ctx: ctx, sessions: sessions, ids: ids, onOpened: onOpened, logger: logger, afterPut: ids.testAfterAdmit}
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
// CaseServer.ts:213-219, :339-354, :377-386 at 2fc8945be). A session not
// installed establishing here reports completed.
//
// The save follows the establishment, as matter.js saves only for an
// established session: on a resume after the initiator's Success
// (CaseServer.ts:213-226 at 2fc8945be), on a full handshake after the
// Success's send (:339-367) — whether that send was acknowledged, gave up
// or failed once it went out. A resume that is not confirmed leaves the
// presented record in the store and gives its id back: matter.js resumes
// from a copy (SessionManager.ts:976-986) and never saves for it. One
// instant differs: the bridge completes a full handshake at the Success's
// first transmission, so the record is saved then, where matter.js saves
// it once the send's acknowledgement wait ended; for one handshake the
// outcome is the same in every branch. Of two handshakes of one peer the
// later one's record stays here, where matter.js keeps the one saved last
// (BD-Matter-CASE-ResumptionRecordInHandshakeOrder).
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
	// Deferred, so that a logger or an OnSessionOpened of the host's that panics
	// leaves the record saved and neither the turn nor the presented id taken.
	defer s.save(p)
	// Logged as the session is established — the state the pickers, the
	// per-peer cap and OnSessionOpened see — not as it was installed:
	// one meaning of "established" for state and log.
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
	return true
}

// save stores p's record, its session established, and gives back the id
// its resume presented — the record holding it is replaced, by this one or
// a later handshake's. A record the store refuses leaves the presented
// record in place, its id claimed, so it resumes nothing more; the session
// stays established (matter.js
// CaseServer.ts:66-97 at 2fc8945be logs a failing save).
func (s *caseEstablishment) save(p *pendingCASE) {
	defer p.turn.end()
	if s.ids.testBeforeRecord != nil {
		s.ids.testBeforeRecord()
	}
	if p.hasRec {
		if err := s.ids.persistAdmitted(s.ctx, p.gen, p.turn, p.rec); err != nil {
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
// id goes back and nothing is saved.
func (s *caseEstablishment) put(p *pendingCASE) {
	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[datatype.SessionID]*pendingCASE{}
	}
	replaced := s.entries[p.entry.SessionID()]
	s.entries[p.entry.SessionID()] = p
	p.put = true
	s.mu.Unlock()
	if replaced != nil && replaced != p {
		replaced.discard(&s.ids.claims)
	}
	if s.afterPut != nil {
		s.afterPut()
	}
}

// abandon ends what an install that did not return left: p, or the claim it had when it
// had no p yet, and its session, nil when none was opened.
func (s *caseEstablishment) abandon(p *pendingCASE, presented *resumeClaim, opened *operational.Entry) {
	if p != nil {
		s.withdraw(p)
	} else {
		s.ids.claims.release(presented)
	}
	s.sessions.CloseEntry(opened)
}

// withdraw ends p, whose install did not return, as a failed handshake ends; its session
// is the caller's to close. One that another install under the same id replaced is
// discarded already.
func (s *caseEstablishment) withdraw(p *pendingCASE) {
	id := p.entry.SessionID()
	s.mu.Lock()
	cur := s.entries[id]
	if cur == p {
		delete(s.entries, id)
	}
	s.mu.Unlock()
	if cur == p || !p.put {
		p.discard(&s.ids.claims)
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
	ctx     context.Context //nolint:containedctx // the node's lifetime values, held by the per-exchange responder
	records store.Resumption
	claims  *resumeClaims
	// logger receives a lookup the store could not answer.
	logger *slog.Logger
}

// lookup is the responder's view of the stored resumption records.
func (c *caseIdentities) lookup(ctx context.Context) resumptionLookup {
	return resumptionLookup{ctx: ctx, records: c.currentRecords(c.resumptions), claims: &c.claims, logger: c.logger}
}

// ClaimResumptionID implements [sigma.ResumptionStore]: the
// id is held from the resume's acceptance until its record was replaced
// or the resume installed nothing, so concurrent copies of one Sigma1 —
// whatever their exchange or source node id — resume once.
func (l resumptionLookup) ClaimResumptionID(id []byte) (release func(), ok bool) {
	claim := l.claims.claim(id)
	if claim == nil {
		return nil, false
	}
	return func() { l.claims.release(claim) }, true
}

// resumeClaims are the resumption ids a resume holds
// ([resumptionLookup.ClaimResumptionID]). The zero value is ready. An id
// stays held while its resume runs. An id whose record could not be
// replaced (the persist failed) stays held for the life of the process,
// also after a later handshake replaced that peer's record: the set is
// bounded by those resumes, each one authenticated (a valid resume MIC
// over a record the store held), not by the store's records.
//
// A claim is one resume's, not the id's: releasing it again, by the bridge after the
// install gave it back or the other way round, never frees the id for a later resume's
// claim of it.
type resumeClaims struct {
	mu   sync.Mutex
	held map[string]*resumeClaim
}

// resumeClaim is one resume's hold of id.
type resumeClaim struct{ id string }

// claim holds id; nil when another resume does.
func (c *resumeClaims) claim(id []byte) *resumeClaim {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, taken := c.held[string(id)]; taken {
		return nil
	}
	if c.held == nil {
		c.held = make(map[string]*resumeClaim)
	}
	claim := &resumeClaim{id: string(id)}
	c.held[claim.id] = claim
	return claim
}

// holder is the claim that holds id, nil for none. The resume being installed asks for
// its own: it holds the id until its install returns.
func (c *resumeClaims) holder(id []byte) *resumeClaim {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held[string(id)]
}

// release gives claim's id back; nil or a claim that holds nothing any more is a no-op.
func (c *resumeClaims) release(claim *resumeClaim) {
	if claim == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held[claim.id] == claim {
		delete(c.held, claim.id)
	}
}

// GetByID implements [sigma.ResumptionStore].
func (l resumptionLookup) GetByID(resumptionID []byte) (*sigma.ResumptionRecord, error) {
	rec, err := l.records.GetResumptionByID(l.ctx, resumptionID)
	if err != nil {
		// The sigma responder reads any error as no record and answers
		// with a full CASE; a store that could not answer is logged first
		// (BD-Matter-ResumptionLookupError).
		if !errors.Is(err, store.ErrResumptionNotFound) && l.logger != nil {
			l.logger.Warn("case.resumption.lookup_failed", slog.String("role", "responder"), slog.Any("err", err))
		}
		return nil, err
	}
	return sigmaResumption(rec), nil
}

// sigmaResumption is what a handshake resumes from of a stored record;
// [storedResumption] is the way back.
func sigmaResumption(rec store.ResumptionRecord) *sigma.ResumptionRecord {
	return &sigma.ResumptionRecord{
		SharedSecret: rec.SharedSecret,
		ResumptionID: rec.ResumptionID,
		FabricIndex:  rec.FabricIndex,
		PeerNodeID:   rec.PeerNodeID,
		PeerCATs:     rec.CASEAuthTags,
	}
}

// storedResumption is the record the node keeps of a session, with what it
// knows of the peer's parameters. Its role is the responder's.
func storedResumption(rec sigma.ResumptionRecord, params sessionparams.Parameters) store.ResumptionRecord {
	return store.ResumptionRecord{
		FabricIndex: rec.FabricIndex, PeerNodeID: rec.PeerNodeID,
		ResumptionID: rec.ResumptionID, SharedSecret: rec.SharedSecret,
		CASEAuthTags: rec.PeerCATs, SessionParameters: params,
	}
}

// rejectingVerifier stands in before the first fabric exists. It fails every
// peer certificate with a message that names the actual cause, rather than
// letting a random ephemeral key surface as an opaque crypto error.
type rejectingVerifier struct{}

// Verify implements [sigma.PeerVerifier].
func (rejectingVerifier) Verify(_, _ []byte) (sigma.PeerIdentity, error) {
	return sigma.PeerIdentity{}, errors.New("node: no fabric installed yet: commission the bridge before opening a CASE session")
}

// handshakeAdapterTTL is the least time a CASE handshake adapter lives before
// the reaper drops it ([caseAdapterTTL]); handshakeReapInterval is how often
// the reaper looks. Named so the calls cannot swap the two durations.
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
// keeps without its bridge — and it is never below [handshakeAdapterTTL].
func caseAdapterTTL(br *Bridge) time.Duration {
	if br == nil {
		return handshakeAdapterTTL
	}
	return max(handshakeAdapterTTL, br.CaseHandshakeLifetime()+handshakeReapInterval)
}

// wireSupersession hands a newer CASE session of the same subscriber the
// subscriptions of the sessions it supersedes, before the eviction its
// establishment causes closes any of them (matter.js
// packages/protocol/src/session/SessionManager.ts:758-777,
// packages/node/src/node/server/ServerSubscription.ts:819-834 at 2fc8945be).
// The bridge's method closes what it moved onto a newer session already
// closed (bridge.Bridge.SessionSuperseded).
func wireSupersession(sessions *operational.Manager, br *Bridge) {
	sessions.OnSessionSuperseded(br.SessionSuperseded)
}
