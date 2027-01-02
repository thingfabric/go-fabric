// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"sync"
	"time"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// FabricConfig configures [NewFabric].
type FabricConfig struct {
	// FabricID is the fabric id; required, not 0.
	FabricID datatype.FabricID
	// RootNodeID is our node id on the fabric, the CaseAdminSubject AddNOC
	// grants Administer to; required, an operational node id.
	RootNodeID datatype.NodeID
	// VendorID is the AdminVendorId of AddNOC (the fabric's root vendor);
	// 0 is the test vendor 0xFFF1, and one above 0xFFF4 is refused.
	VendorID datatype.VendorID
	// IPK is the 16-byte identity protection key (the epoch key AddNOC
	// carries); nil draws one from Rand.
	IPK []byte
	// Label is the fabric label UpdateFabricLabel sets: at most
	// [MaxLabelLength] bytes, else [ErrLabel].
	Label string
	// FabricIndex is our index of the fabric; 0 is 1.
	FabricIndex datatype.FabricIndex
	// CATs are the CASE Authenticated Tags of our own NOC.
	CATs []uint32
	// Rand is the randomness of our key and the IPK; nil is crypto/rand.
	// The key's generation ignores it since Go 1.26 (crypto/ecdsa; see
	// ca.Config.Rand); the IPK is drawn from it.
	Rand io.Reader
	// Store keeps the fabric across restarts; nil keeps nothing (a new
	// key, NOC and IPK every NewFabric). With a Store, NewFabric loads the
	// stored record when there is one — the same fabric id, root node id,
	// IPK, index, label, key and NOC — and otherwise mints them and saves
	// the record. A stored record wins over the fields above; a non-zero
	// FabricID or RootNodeID that differs from it is [ErrFabricMismatch].
	Store ca.FabricStore
	// OperationalSigner, when set, is our operational key: a P-256
	// crypto.Signer whose private key the store never sees (a key file,
	// an HSM, a KMS); CASE signs Sigma3 through it. The NOC is issued for
	// its public key; the stored record holds the NOC, the public key and
	// a KeyRef ([ca.KeyRefOf]), no private key. A stored NOC for another
	// key is refused with [ca.ErrConfig] (with [ErrFabricMismatch]) and the
	// record kept; a stored private key of the signer's key leaves the
	// record. matter.js has no such seam
	// (Fabric.ts:50-76 keeps #keyPair).
	OperationalSigner crypto.Signer
	// Logger receives the fabric's load warnings — a stored label cut to
	// [MaxLabelLength] bytes, a failed save of the cut; nil discards them, as [Config.Logger] and
	// [NewFabricAuthority]. In [FabricAuthority.DefaultFabric] nil is the
	// authority's logger.
	Logger *slog.Logger
}

// ErrFabricMismatch is a stored fabric record that does not fit: its
// fabric id or root node id differs from a non-zero FabricConfig value, or
// it was made under another root than the CA's.
var ErrFabricMismatch = errors.New("commissioner: stored fabric does not match")

// Fabric is our side of a fabric the commissioner commissions into:
// [handshake.Fabric] (our operational identity, the root public key, the
// verifier) and what the flow needs of matter.js Fabric
// (packages/protocol/src/fabric/Fabric.ts:61-74 at 2fc8945be): the fabric id,
// the root node id, the root vendor id (Fabric.ts:259), the identity
// protection key, the label (Fabric.ts:189) and the fabric index
// (Fabric.ts:554). The flow hands them to the device
// (ControllerCommissioningFlow.ts:1563-1565,
// ControllerCommissioningFlow.ts:1608).
//
// A Fabric must not be copied after first use: it holds the label's
// locks. The zero value is usable for [Fabric.SetLabel] and
// [Fabric.CurrentLabel].
type Fabric struct {
	handshake.Fabric
	FabricID     datatype.FabricID
	RootNodeID   datatype.NodeID
	RootVendorID datatype.VendorID
	IPK          []byte
	FabricIndex  datatype.FabricIndex
	// CA is the authority that issues the fabric's NOCs.
	CA *ca.CA

	keyRef string // set: Identity.Signer is FabricConfig.OperationalSigner
	// key is the operational key this package generated or loaded, nil
	// when FabricConfig.OperationalSigner keeps it; Identity.Signer is
	// key then, and fabricRecord persists it from here.
	key *ecdsa.PrivateKey
	// label is the fabric label ([Fabric.CurrentLabel]), guarded by labelMu,
	// which no store call is made under: CurrentLabel, which the flow reads
	// at step 98.1, never waits for one.
	label   string
	labelMu sync.RWMutex
	// records is where the fabric is stored; nil without a store.
	records *fabricRecords
}

// fabricRecords is a store of a fabric with the lock everything that changes
// its record holds from the read the change rests on to the save. The lock is
// the authority's, shared by the fabrics it returns, or, for a fabric of
// [NewFabric], that fabric's own. It is no lock of the store: two authorities
// over one store, or a fabric of NewFabric beside an authority, are not
// protected from each other.
type fabricRecords struct {
	mu    *sync.Mutex
	store ca.FabricStore
}

// recordsOf is st under mu; nil for no store.
func recordsOf(st ca.FabricStore, mu *sync.Mutex) *fabricRecords {
	if st == nil {
		return nil
	}
	return &fabricRecords{mu: mu, store: st}
}

// load is the stored record, found false for none and without a store. The
// caller holds mu.
func (r *fabricRecords) load(ctx context.Context) (rec ca.FabricRecord, found bool, err error) {
	if r == nil {
		return ca.FabricRecord{}, false, nil
	}
	if rec, found, err = r.store.LoadFabric(ctx); err != nil {
		return ca.FabricRecord{}, false, fmt.Errorf("commissioner: load fabric: %w", err)
	}
	return rec, found, nil
}

// save replaces the stored record; it does nothing without a store. The
// caller holds mu. Whoever changes a fabric returns it only after its save:
// nothing runs on a key the store does not hold.
func (r *fabricRecords) save(ctx context.Context, rec ca.FabricRecord) error {
	if r == nil {
		return nil
	}
	if err := r.store.SaveFabric(ctx, rec); err != nil {
		return fmt.Errorf("commissioner: save fabric: %w", err)
	}
	return nil
}

// MaxLabelLength is the longest fabric label, in bytes of its UTF-8
// encoding — the bound a device enforces, connectedhomeip's
// kFabricLabelMaxLengthInBytes (src/credentials/FabricTable.h:48 at
// 043d5633) and this module's device side. matter.js's Fabric.setLabel
// counts the label's UTF-8 bytes against the same 32 since #4995
// (packages/protocol/src/fabric/Fabric.ts:194, Fabric.MAX_LABEL_BYTES
// :727 at 2fc8945be): both count bytes. The module's choice.
const MaxLabelLength = 32

// ErrLabel is a fabric label longer than [MaxLabelLength] bytes: refused
// by [NewFabric], [FabricAuthority.CreateFabric] and [Fabric.SetLabel]
// for the label they are given. A stored record's longer label is not
// refused: the load cuts it to the bound (see [NewFabric]).
var ErrLabel = errors.New("commissioner: fabric label must be at most 32 bytes long")

// validLabel is the one check of a fabric label given at creation and in
// SetLabel; a stored label is cut at load instead (storedLabel).
func validLabel(label string) error {
	if len(label) > MaxLabelLength {
		return ErrLabel
	}
	return nil
}

// storedLabel is a stored fabric label held to [MaxLabelLength] bytes: a
// longer one — stored by v0.22.x, whose SetLabel bounded the label in
// runes — is cut to the longest prefix of at most MaxLabelLength bytes
// that ends between two characters, with a warning through log (nil
// discards it), as
// cluster/core BasicInformation.RestoreNodeLabel cuts a stored NodeLabel
// (cluster/core/basic_information.go, shortenStored, by the cut
// truncateUTF8 in cluster/core/utf8.go) (go-fabric #587). shortened
// reports whether it was cut; openFabric then saves the record once with
// the cut label.
//
// Mirrors matter.js packages/protocol/src/fabric/FabricManager.ts:39-48
// (shortenStoredLabel): the stored label truncated to
// Fabric.MAX_LABEL_BYTES in UTF-8 and the cut warned naming both values.
func storedLabel(label string, log *slog.Logger) (_ string, shortened bool) {
	if len(label) <= MaxLabelLength {
		return label, false
	}
	cut := MaxLabelLength
	for cut > 0 && !utf8.RuneStart(label[cut]) {
		cut--
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	log.Warn("matter.controller.fabric.stored_label_shortened",
		slog.Int("max_bytes", MaxLabelLength), slog.String("stored", label), slog.String("label", label[:cut]))
	return label[:cut], true
}

// CurrentLabel is the fabric's label: the one it was built with, or the
// one [Fabric.SetLabel] set last.
func (f *Fabric) CurrentLabel() string {
	f.labelMu.RLock()
	defer f.labelMu.RUnlock()
	return f.label
}

// SetLabel sets the fabric's label and saves the fabric record when it
// changed — after matter.js Fabric.setLabel
// (packages/protocol/src/fabric/Fabric.ts:193-204 at 2fc8945be), which sets
// it (:202) before it persists (:203), and bounds the label at 32 UTF-8
// bytes (:194-198, Fabric.MAX_LABEL_BYTES :727); here the bound is
// [MaxLabelLength] bytes, the same, and a
// changed label is persisted before it takes effect (the module's own
// rule): a longer one is [ErrLabel], an unchanged one is nothing. The stored
// record keeps everything but its label, so a key rotated since f was loaded
// stays; when the store holds another fabric by now, or none, that is
// [ErrFabricMismatch] and the store stays as it is. The commissioner gives
// the new label to the nodes it commissions from then on; a client.Registry
// reconciles it to the nodes commissioned before (Registry.SetFabricLabel).
func (f *Fabric) SetLabel(ctx context.Context, label string) error {
	if err := validLabel(label); err != nil {
		return err
	}
	if f.records != nil {
		f.records.mu.Lock()
		defer f.records.mu.Unlock()
	}
	return f.setLabel(ctx, label)
}

// setLabel is SetLabel; the caller holds the lock of f.records.
func (f *Fabric) setLabel(ctx context.Context, label string) error {
	if f.records != nil && f.CurrentLabel() != label {
		rec, found, err := f.records.load(ctx)
		if err != nil {
			return err
		}
		if !found {
			// The store was emptied since f was stored: f's record, and the
			// key in it, is not to come back with a label.
			return fmt.Errorf("%w: the store holds no fabric any more", ErrFabricMismatch)
		}
		if rec.FabricID != f.FabricID || rec.RootNodeID != f.RootNodeID || !bytes.Equal(rec.IPK, f.IPK) {
			return fmt.Errorf("%w: the store holds another fabric", ErrFabricMismatch)
		}
		rec.Label = label
		if err := f.records.save(ctx, rec); err != nil {
			return err
		}
	}
	f.holdLabel(label)
	return nil
}

// holdLabel is label as the fabric's from now on, whatever its record says.
func (f *Fabric) holdLabel(label string) {
	f.labelMu.Lock()
	defer f.labelMu.Unlock()
	f.label = label
}

// NewFabric loads the fabric cfg.Store keeps, or mints our own key and NOC
// through c and builds the fabric's operational identity — the key, the NOC, the ICAC, the operational IPK
// (sigma.DeriveOperationalIPK over the compressed fabric id), the ids —
// as bridge/bridgetest's Commissioner.identity does for its test CA.
//
// A stored label longer than [MaxLabelLength] bytes is not refused: the
// load cuts it to the bound between two characters and warns through
// cfg.Logger (nil discards the warning), and the record is saved once with
// the cut label; a failed save is warned and the load goes on, the cut
// repeated at the next load. cfg.Label itself is still [ErrLabel] when
// longer.
//
// Calls on one store are not serialised with each other, nor with a
// [FabricAuthority] over it: one owner opens a store's fabric.
func NewFabric(ctx context.Context, c *ca.CA, cfg FabricConfig) (*Fabric, error) {
	mu := new(sync.Mutex)
	mu.Lock() // no one else has it yet: openFabric's rule
	defer mu.Unlock()
	f, _, err := openFabric(ctx, c, cfg, recordsOf(cfg.Store, mu))
	return f, err
}

// openFabric is the fabric records holds, or, minted true, the new one it
// holds from now on. The caller holds the lock of records.
func openFabric(ctx context.Context, c *ca.CA, cfg FabricConfig, records *fabricRecords) (f *Fabric, minted bool, err error) {
	if c == nil {
		return nil, false, errors.New("commissioner: NewFabric needs a CA")
	}
	if err := validLabel(cfg.Label); err != nil {
		return nil, false, err
	}
	rec, found, err := records.load(ctx)
	if err != nil {
		return nil, false, err
	}
	if !found {
		f, err = createFabric(ctx, c, cfg, records)
		return f, err == nil, err
	}
	if err := checkRecord(c, cfg, rec); err != nil {
		return nil, false, err
	}
	stored := rec
	var shortened bool
	rec.Label, shortened = storedLabel(rec.Label, cfg.Logger)
	f, renewed, err := restoreFabric(ctx, c, cfg, rec)
	if err != nil {
		return nil, false, err
	}
	switch {
	case renewed:
		if err := records.save(ctx, fabricRecord(f, c)); err != nil {
			return nil, false, err
		}
	case shortened:
		// Every other field as stored, so the next load neither cuts nor
		// warns again. A failed save is warned and the load goes on with the
		// cut label; the record keeps the stored one, cut again at the next
		// load. Mirrors matter.js
		// packages/protocol/src/fabric/FabricManager.ts:93-101: the shortened
		// configs are written back at once when any changed, and a failed write
		// is warned — "they are shortened again at the next start".
		stored.Label = rec.Label
		if err := records.save(ctx, stored); err != nil && cfg.Logger != nil {
			cfg.Logger.WarnContext(ctx, "matter.controller.fabric.stored_label_save_failed",
				slog.String("label", rec.Label), slog.Any("err", err))
		}
	}
	f.records = records
	return f, false, nil
}

// createFabric mints a fabric and stores it. The caller holds the lock of
// records and found no record there.
func createFabric(ctx context.Context, c *ca.CA, cfg FabricConfig, records *fabricRecords) (*Fabric, error) {
	f, err := mintFabric(ctx, c, cfg)
	if err != nil {
		return nil, err
	}
	if err := records.save(ctx, fabricRecord(f, c)); err != nil {
		return nil, err
	}
	f.records = records
	return f, nil
}

// mintFabric is a fabric with a NOC the CA issues now, for a new key or for
// cfg.OperationalSigner's. It reads and writes no store.
func mintFabric(ctx context.Context, c *ca.CA, cfg FabricConfig) (*Fabric, error) {
	if err := validLabel(cfg.Label); err != nil {
		return nil, err
	}
	if cfg.FabricID == 0 {
		return nil, errors.New("commissioner: fabric id 0")
	}
	if !isOperationalNodeID(cfg.RootNodeID) {
		return nil, fmt.Errorf("commissioner: root node id 0x%016X is not an operational node id", cfg.RootNodeID)
	}
	// Mirrors matter.js packages/protocol/src/fabric/FabricAuthority.ts:47, :139-147
	// (createFabric): an unset admin vendor id is DEFAULT_ADMIN_VENDOR_ID,
	// a reserved one is refused before anything is minted.
	switch {
	case cfg.VendorID == 0:
		cfg.VendorID = defaultAdminVendorID
	case cfg.VendorID > maxOperationalVendorID:
		return nil, fmt.Errorf("commissioner: vendor ID %#x cannot be an administrator's: AddNOC does not take 0x0000 or a value above 0xFFF4", cfg.VendorID)
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.Reader
	}
	if cfg.FabricIndex == 0 {
		cfg.FabricIndex = 1
	}
	ipk := cfg.IPK
	if ipk == nil {
		ipk = make([]byte, 16)
		if _, err := io.ReadFull(cfg.Rand, ipk); err != nil {
			return nil, fmt.Errorf("commissioner: IPK: %w", err)
		}
	}
	if len(ipk) != 16 {
		return nil, fmt.Errorf("commissioner: IPK of %d bytes, want 16", len(ipk))
	}
	var key *ecdsa.PrivateKey
	var pub []byte
	var err error
	if cfg.OperationalSigner != nil {
		if pub, err = ca.P256PublicKey(cfg.OperationalSigner); err != nil {
			return nil, fmt.Errorf("commissioner: operational signer: %w", err)
		}
	} else {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), cfg.Rand); err != nil {
			return nil, fmt.Errorf("commissioner: key: %w", err)
		}
		if pub, err = key.PublicKey.Bytes(); err != nil {
			return nil, err
		}
	}
	noc, err := c.GenerateNOC(ctx, pub, cfg.FabricID, cfg.RootNodeID, cfg.CATs)
	if err != nil {
		return nil, err
	}
	return buildFabric(c, cfg, ipk, key, noc)
}

// checkRecord refuses a stored record that is another fabric than the one
// configured, was made under another root, or is incomplete.
func checkRecord(c *ca.CA, cfg FabricConfig, rec ca.FabricRecord) error {
	if cfg.FabricID != 0 && cfg.FabricID != rec.FabricID {
		return fmt.Errorf("%w: fabric id 0x%016X, stored 0x%016X", ErrFabricMismatch, cfg.FabricID, rec.FabricID)
	}
	if cfg.RootNodeID != 0 && cfg.RootNodeID != rec.RootNodeID {
		return fmt.Errorf("%w: root node id 0x%016X, stored 0x%016X", ErrFabricMismatch, cfg.RootNodeID, rec.RootNodeID)
	}
	if len(rec.RootPublicKey) > 0 && !bytes.Equal(rec.RootPublicKey, c.RootPublicKey()) {
		return fmt.Errorf("%w: the record was made under another root", ErrFabricMismatch)
	}
	if rec.FabricID == 0 || !isOperationalNodeID(rec.RootNodeID) || len(rec.IPK) != 16 {
		return fmt.Errorf("%w: stored record is incomplete", ErrFabricMismatch)
	}
	return nil
}

// restoreFabric rebuilds the fabric of the stored record rec, for the one
// fabric a controller owns — the load half of matter.js FabricManager's
// construction (FabricManager.ts:85-89 at 2fc8945be, Fabric.create over each
// stored Fabric.Config). It writes nothing; renewed says that the record no
// longer describes the fabric and is to be replaced.
//
// A stored operational key is never dropped: a record with a key pair but no
// NOC, or a NOC but no key pair, and one whose NOC is not the configured
// signer's are refused with [ca.ErrConfig]. A record that keeps neither gets
// a NOC minted under its ids.
func restoreFabric(ctx context.Context, c *ca.CA, cfg FabricConfig, rec ca.FabricRecord) (f *Fabric, renewed bool, err error) {
	cfg.FabricID, cfg.RootNodeID, cfg.VendorID = rec.FabricID, rec.RootNodeID, rec.RootVendorID
	cfg.Label, cfg.FabricIndex, cfg.IPK = rec.Label, max(rec.FabricIndex, 1), rec.IPK
	private := rec.KeyPair != nil && len(rec.KeyPair.PrivateKey) > 0
	hasKey := private || rec.KeyPair != nil && len(rec.KeyPair.PublicKey) > 0
	hasNOC := len(rec.NOC) > 0
	switch {
	case hasKey != hasNOC:
		return nil, false, fmt.Errorf("%w: %w: the stored fabric holds its operational key pair or its NOC without the other", ErrFabricMismatch, ca.ErrConfig)
	case cfg.OperationalSigner == nil && rec.KeyRef != "" && !private:
		return nil, false, fmt.Errorf("%w: the operational key %q is not configured (FabricConfig.OperationalSigner)", ErrFabricMismatch, rec.KeyRef)
	case !hasNOC:
		f, err = mintFabric(ctx, c, cfg)
		return f, err == nil, err
	case cfg.OperationalSigner != nil:
		if err := checkSigner(c, cfg.OperationalSigner, rec); err != nil {
			return nil, false, err
		}
		f, err = buildFabric(c, cfg, rec.IPK, nil, rec.NOC)
		// A record that still holds the private key the signer now keeps is
		// saved again without it.
		return f, err == nil && (private || rec.KeyRef != f.keyRef), err
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), rec.KeyPair.PrivateKey)
	if err != nil {
		return nil, false, fmt.Errorf("%w: operational key: %w", ErrFabricMismatch, err)
	}
	if err := checkStoredNOC(c, rec, &key.PublicKey); err != nil {
		return nil, false, err
	}
	f, err = buildFabric(c, cfg, rec.IPK, key, rec.NOC)
	return f, false, err
}

// checkSigner holds an operational signer to the stored certificate, as the
// CA holds its signers (ca.Config.RootSigner): the NOC is for the signer's
// key and passes checkStoredNOC, or it is refused with [ca.ErrConfig].
func checkSigner(c *ca.CA, signer crypto.Signer, rec ca.FabricRecord) error {
	pub, err := ca.P256PublicKey(signer)
	if err != nil {
		return fmt.Errorf("commissioner: operational signer: %w", err)
	}
	noc, err := mattercert.Decode(rec.NOC)
	if err != nil {
		return fmt.Errorf("%w: %w: the stored NOC: %w", ErrFabricMismatch, ca.ErrConfig, err)
	}
	if !bytes.Equal(noc.PublicKey, pub) {
		return fmt.Errorf("%w: %w: the operational signer's key is not the stored NOC's", ErrFabricMismatch, ca.ErrConfig)
	}
	key, _ := signer.Public().(*ecdsa.PublicKey) // P-256 ECDSA: ca.P256PublicKey above
	if err := checkStoredNOC(c, rec, key); err != nil {
		return fmt.Errorf("%w: %w", ca.ErrConfig, err)
	}
	return nil
}

// checkStoredNOC holds a stored NOC to the record it is stored in: it
// verifies under the CA (with the CA's ICAC), it is for the stored key,
// and it names the record's node and fabric. A NOC that does not would
// fail at the first CASE or AddNOC with an error that names nothing.
func checkStoredNOC(c *ca.CA, rec ca.FabricRecord, key *ecdsa.PublicKey) error {
	peer, err := c.Verifier().Verify(rec.NOC, c.ICACCert())
	if err != nil {
		return fmt.Errorf("%w: the stored NOC does not verify under the CA: %w", ErrFabricMismatch, err)
	}
	if !peer.PublicKey.Equal(key) {
		return fmt.Errorf("%w: the stored NOC is not for the stored operational key", ErrFabricMismatch)
	}
	noc, err := mattercert.Decode(rec.NOC)
	if err != nil {
		return fmt.Errorf("%w: the stored NOC: %w", ErrFabricMismatch, err)
	}
	if noc.Subject.NodeID() != rec.RootNodeID || noc.Subject.FabricID() != rec.FabricID {
		return fmt.Errorf("%w: the stored NOC names node 0x%016X on fabric 0x%016X, the record node 0x%016X on fabric 0x%016X",
			ErrFabricMismatch, noc.Subject.NodeID(), noc.Subject.FabricID(), rec.RootNodeID, rec.FabricID)
	}
	return nil
}

// fabricRecord is the record of f, its key and NOC included — the public
// key and the KeyRef only when a signer keeps the key.
func fabricRecord(f *Fabric, c *ca.CA) ca.FabricRecord {
	r := ca.FabricRecord{
		FabricID: f.FabricID, RootNodeID: f.RootNodeID, RootVendorID: f.RootVendorID,
		IPK: f.IPK, FabricIndex: f.FabricIndex, Label: f.CurrentLabel(), RootPublicKey: c.RootPublicKey(),
	}
	if id := f.Identity; id != nil && f.key == nil && id.Signer != nil {
		pub, _ := ca.P256PublicKey(id.Signer) // checked when the fabric was built
		r.KeyPair, r.NOC, r.KeyRef = &ca.KeyPair{PublicKey: pub}, id.NOC, f.keyRef
		return r
	}
	if id := f.Identity; id != nil && f.key != nil {
		pub, _ := f.key.PublicKey.Bytes() // a P-256 key this package generated or parsed
		priv, _ := f.key.Bytes()
		r.KeyPair, r.NOC = &ca.KeyPair{PublicKey: pub, PrivateKey: priv}, id.NOC
	}
	return r
}

// buildFabric is the operational identity over a key and its NOC: the
// compressed fabric id, the operational IPK (sigma.DeriveOperationalIPK),
// the root public key and the CA's verifier. key is nil when
// cfg.OperationalSigner keeps the key.
func buildFabric(c *ca.CA, cfg FabricConfig, ipk []byte, key *ecdsa.PrivateKey, noc []byte) (*Fabric, error) {
	root := c.RootPublicKey()
	cfid, err := ca.CompressedFabricID(root, cfg.FabricID)
	if err != nil {
		return nil, err
	}
	opIPK, err := sigma.DeriveOperationalIPK(ipk, cfid)
	if err != nil {
		return nil, err
	}
	id := &sigma.Identity{
		NOC: noc, ICAC: c.ICACCert(),
		NodeID: cfg.RootNodeID, FabricID: cfg.FabricID, CompressedFabricID: cfid,
		IPK: opIPK, FabricIndex: cfg.FabricIndex,
	}
	var keyRef string
	switch {
	case key != nil:
		id.Signer = key
	case cfg.OperationalSigner == nil:
		return nil, errors.New("commissioner: no operational key")
	default:
		id.Signer, keyRef = cfg.OperationalSigner, ca.KeyRefOf(cfg.OperationalSigner)
	}
	return &Fabric{
		Fabric: handshake.Fabric{
			Identity:      id,
			RootPublicKey: root,
			Verifier:      c.Verifier(),
		},
		keyRef:       keyRef,
		key:          key,
		FabricID:     cfg.FabricID,
		RootNodeID:   cfg.RootNodeID,
		RootVendorID: cfg.VendorID,
		IPK:          append([]byte(nil), ipk...),
		label:        cfg.Label,
		FabricIndex:  cfg.FabricIndex,
		CA:           c,
	}, nil
}

// NotBefore is when the validity of the fabric's root certificate starts, an
// instant that has passed on every right clock; zero when the certificate
// states none.
func (f *Fabric) NotBefore() time.Time {
	root, err := mattercert.Decode(f.CA.RootCert())
	if err != nil || root.NotBefore == 0 {
		return time.Time{}
	}
	epoch := time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC) // Matter §7.19.2.4
	return epoch.Add(time.Duration(min(root.NotBefore, math.MaxUint32)) * time.Second)
}

// AddressOf is the peer address of nodeID on the fabric — matter.js
// Fabric.addressOf (Fabric.ts:514-516).
func (f *Fabric) AddressOf(nodeID datatype.NodeID) exchange.PeerAddress {
	return exchange.PeerAddress{FabricIndex: f.FabricIndex, NodeID: nodeID}
}

// Lookup is the fabric of a peer address when it is this fabric's — a
// peer.Context.Fabrics for a set of one fabric.
func (f *Fabric) Lookup(a exchange.PeerAddress) (handshake.Fabric, bool) {
	if a.FabricIndex != f.FabricIndex {
		return handshake.Fabric{}, false
	}
	return f.Fabric, true
}

// Admin vendor ids of a new fabric.
const (
	// defaultAdminVendorID is matter.js DEFAULT_ADMIN_VENDOR_ID
	// (FabricAuthority.ts:47), the test vendor.
	defaultAdminVendorID datatype.VendorID = 0xFFF1
	// maxOperationalVendorID is the upper bound of matter.js's VendorId
	// constructor (packages/types/src/datatype/VendorId.ts:22). Its
	// isOperational applies the bound (VendorId.ts:44).
	maxOperationalVendorID datatype.VendorID = 0xFFF4
)

// Operational node id range — matter.js packages/types/src/datatype/
// NodeId.ts:27-28 (OPERATIONAL_NODE_MIN, OPERATIONAL_NODE_MAX) at 2fc8945be.
const (
	operationalNodeMin datatype.NodeID = 0x0000_0000_0000_0001
	operationalNodeMax datatype.NodeID = 0xFFFF_FFEF_FFFF_FFFF
)

func isOperationalNodeID(id datatype.NodeID) bool {
	return id >= operationalNodeMin && id <= operationalNodeMax
}
