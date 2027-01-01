// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/fabric/FabricAuthority.ts (matter.js) — pin lifts are followed function by function.

package commissioner

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// FabricAuthority is the authority over the fabrics one CA controls —
// matter.js FabricAuthority (packages/protocol/src/fabric/FabricAuthority.ts:49-207
// at 2fc8945be): it creates a fabric ([FabricAuthority.CreateFabric]),
// returns the default one ([FabricAuthority.DefaultFabric]), which rotates
// a stored fabric's operational key once per authority — once per runtime
// — and reports every fabric it creates ([FabricAuthority.OnFabricAdded]).
// It is safe for concurrent use; a store has one authority, as two over one
// store are not protected from each other.
//
// matter.js's FabricManager holds several fabrics under one authority; a Go
// controller keeps one in its ca.FabricStore, so the authority works on
// the fabric of FabricConfig.Store. FabricBuilder (the builder the
// rotation's new fabric comes from, FabricBuilder.updateOperationalCert)
// is [FabricAuthority.DefaultFabric]'s own step here.
type FabricAuthority struct {
	ca  *ca.CA
	log *slog.Logger

	// mu is the lock of the stored fabric ([fabricRecords]): it is held from
	// the read of the record to its save, across the CA's signer and the
	// store, so two calls agree on one fabric and one rotation. It guards
	// rotated. The observers run without it.
	mu      sync.Mutex
	rotated map[datatype.FabricIndex]bool // #rotatedFabricIndices (FabricAuthority.ts:57)
	// notRenewed is NotRenewed's, guarded by mu.
	notRenewed error
	added      observe.ContextListeners[*Fabric]
}

// NewFabricAuthority returns the authority of c; a nil logger discards.
func NewFabricAuthority(c *ca.CA, log *slog.Logger) *FabricAuthority {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &FabricAuthority{ca: c, log: log, rotated: map[datatype.FabricIndex]bool{}}
}

// CA is the authority's certificate authority (FabricAuthority.ts:80-82).
func (a *FabricAuthority) CA() *ca.CA { return a.ca }

// OnFabricAdded calls fn with every fabric [FabricAuthority.CreateFabric]
// creates, after it was persisted — the fabricAdded observable
// (FabricAuthority.ts:119-121, :176) — until the returned function is called. ctx is
// CreateFabric's without its cancellation: the fabric is persisted when fn
// runs. The observers run in the order they were registered; one that
// panics is logged and the others still run.
func (a *FabricAuthority) OnFabricAdded(fn func(ctx context.Context, f *Fabric)) (unsubscribe func()) {
	return a.added.Add(fn)
}

// CreateFabric mints a new fabric under the authority's CA and saves it in
// cfg.Store — createFabric (FabricAuthority.ts:130-179): our node id, the IPK, the admin
// vendor id (reserved ones refused), the label, the NOC; then
// fabricAdded. A store that holds a fabric already is an error and keeps
// its record: the store holds one fabric, and replacing it would drop the
// key, NOC and IPK every node commissioned before trusts. Replacing a
// fabric is erasing the controller's state first.
func (a *FabricAuthority) CreateFabric(ctx context.Context, cfg FabricConfig) (*Fabric, error) {
	f, err := a.create(ctx, cfg)
	if err != nil {
		return nil, err
	}
	a.created(ctx, f)
	return f, nil
}

func (a *FabricAuthority) create(ctx context.Context, cfg FabricConfig) (*Fabric, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ca == nil {
		return nil, errors.New("commissioner: CreateFabric needs a CA")
	}
	records := recordsOf(cfg.Store, &a.mu)
	if _, found, err := records.load(ctx); err != nil {
		return nil, err
	} else if found {
		return nil, errFabricExists
	}
	return createFabric(ctx, a.ca, cfg, records)
}

// created tells the observers of f, which is stored.
func (a *FabricAuthority) created(ctx context.Context, f *Fabric) {
	a.log.DebugContext(ctx, "matter.controller.fabric.created", slog.Int("fabric_index", int(f.FabricIndex)))
	a.added.Emit(ctx, a.log, "matter.controller.fabric.observer_panic", "fabric_added", f)
}

// DefaultFabric is the authority's fabric — defaultFabric (FabricAuthority.ts:84-107): the
// fabric cfg.Store holds, its label set to cfg.Label, and, with rotateNOC,
// its operational key rotated the first time this authority returns it
// (a new key pair and a new NOC from the CA under the stored NOC's fabric
// id, node id and CASE Authenticated Tags, saved over the old record,
// :181-205); without a stored fabric a new one is created. matter.js
// rotates by default (rotateNoc = true, :86-88): each start of a
// controller that keeps its own fabric derives a fresh key for the same
// logical fabric, which the peers trust under the same CA
// (packages/matter.js/src/MatterController.ts:402-415).
//
// A fabric whose key a FabricConfig.OperationalSigner keeps is not
// rotated: the key is the signer's, not the authority's to replace. A
// fabric that is not rotated — a signer's, or any with rotateNOC false —
// whose stored NOC has a serial that is not canonical DER (a NOC issued
// before v0.34.0 with a certificate id of 128–255, …) gets a new NOC for
// the same key instead, so it verifies on CHIP-SDK nodes (issue 693,
// BD-Matter-CertSerialIsDERIntegerContent); a rotated one gets a
// canonical NOC by the rotation.
//
// The stored key and NOC were verified when they were loaded (the chain, the
// key and the subject, not the dates), so a new NOC that cannot be issued or
// saved (a full disk, a signer that does not answer) is logged at Warn
// (matter.controller.fabric.noc_not_renewed) and the stored fabric is
// returned; [FabricAuthority.NotRenewed] says why, and the next call tries
// again. So is a label that cannot be saved
// (matter.controller.fabric.label_save_failed): the fabric carries it, the
// record does not. An end of ctx, [ErrNodeIDChanged] and a fabric that is to
// be created stay errors.
func (a *FabricAuthority) DefaultFabric(ctx context.Context, cfg FabricConfig, rotateNOC bool) (*Fabric, error) {
	if cfg.Logger == nil {
		cfg.Logger = a.log // the load's warnings go through the authority's logger
	}
	f, minted, err := a.open(ctx, cfg, rotateNOC)
	if err != nil {
		return nil, err
	}
	if minted {
		a.created(ctx, f)
	}
	return f, nil
}

// NotRenewed is why the last [FabricAuthority.DefaultFabric] returned the
// stored fabric in place of one with a new NOC; nil when it had none to make or
// made it.
func (a *FabricAuthority) NotRenewed() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.notRenewed
}

// open is DefaultFabric but for the observers.
func (a *FabricAuthority) open(ctx context.Context, cfg FabricConfig, rotateNOC bool) (f *Fabric, minted bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f, minted, err = openFabric(ctx, a.ca, cfg, recordsOf(cfg.Store, &a.mu))
	if err != nil || minted {
		return f, minted, err
	}
	var renewed *Fabric
	if rotateNOC && cfg.OperationalSigner == nil {
		renewed, err = a.rotate(ctx, f, cfg.Rand)
	} else {
		renewed, err = a.reissueNonCanonicalNOC(ctx, f, cfg.OperationalSigner)
	}
	switch {
	case err == nil:
		f, a.notRenewed = renewed, nil
	case ctx.Err() != nil || errors.Is(err, ErrNodeIDChanged):
		return nil, false, err
	default:
		a.notRenewed = err
		a.log.WarnContext(ctx, "matter.controller.fabric.noc_not_renewed", slog.Int("fabric_index", int(f.FabricIndex)),
			slog.String("detail", "the controller goes on with its stored key and certificate, whose dates are not checked; the next start tries again"), slog.Any("err", err))
	}
	if cfg.Label == "" {
		return f, false, nil
	}
	err = f.setLabel(ctx, cfg.Label)
	switch {
	case err == nil:
	case ctx.Err() != nil || errors.Is(err, ErrFabricMismatch):
		return nil, false, err
	default:
		f.holdLabel(cfg.Label)
		a.log.WarnContext(ctx, "matter.controller.fabric.label_save_failed", slog.String("label", cfg.Label), slog.Any("err", err))
	}
	return f, false, nil
}

// reissueNonCanonicalNOC returns f unchanged when its NOC's serial is
// canonical DER (mattercert.SerialNumberIsCanonical), and otherwise f with
// a new NOC for the same key. The old NOC verifies here
// (mattercert.VerifySignature's matter.js-form attempt) but not on a
// CHIP-SDK node (issue 693). The caller holds a.mu.
func (a *FabricAuthority) reissueNonCanonicalNOC(ctx context.Context, f *Fabric, signer crypto.Signer) (*Fabric, error) {
	noc, err := mattercert.Decode(f.Identity.NOC)
	if err != nil {
		return nil, fmt.Errorf("commissioner: reissue NOC: %w", err)
	}
	if mattercert.SerialNumberIsCanonical(noc.SerialNumber) {
		return f, nil
	}
	reissued, err := a.replaceNOC(ctx, f, noc.Subject, noc.PublicKey, f.key, signer)
	if err != nil {
		return nil, fmt.Errorf("commissioner: reissue NOC: %w", err)
	}
	a.log.WarnContext(ctx, "matter.controller.fabric.noc_reissued",
		slog.Int("fabric_index", int(f.FabricIndex)), slog.String("serial", hex.EncodeToString(noc.SerialNumber)),
		slog.String("reason", "the NOC's serial is not canonical DER and does not verify on CHIP-SDK nodes"))
	return reissued, nil
}

// replaceNOC is f with a new NOC from the CA for pub, under the fabric id,
// node id and CASE Authenticated Tags of the old one's subject, stored over
// the old record. key is pub's private key, nil when signer keeps it. The
// caller holds a.mu.
func (a *FabricAuthority) replaceNOC(ctx context.Context, f *Fabric, subject mattercert.DistinguishedName, pub []byte, key *ecdsa.PrivateKey, signer crypto.Signer) (*Fabric, error) {
	noc, err := a.ca.GenerateNOC(ctx, pub, subject.FabricID(), subject.NodeID(), subject.CASEAuthTags())
	if err != nil {
		return nil, err
	}
	renewed, err := buildFabric(a.ca, FabricConfig{
		FabricID: f.FabricID, RootNodeID: f.RootNodeID, VendorID: f.RootVendorID,
		Label: f.CurrentLabel(), FabricIndex: f.FabricIndex, OperationalSigner: signer, Logger: a.log,
	}, f.IPK, key, noc)
	if err != nil {
		return nil, err
	}
	if err := f.records.save(ctx, fabricRecord(renewed, a.ca)); err != nil {
		return nil, err
	}
	renewed.records = f.records
	return renewed, nil
}

// errFabricExists is CreateFabric on a store that holds a fabric.
var errFabricExists = errors.New("commissioner: the store holds a fabric already; CreateFabric does not replace it")

// ErrNodeIDChanged is a stored fabric whose NOC names another node than
// the fabric's root node id: its key cannot be rotated (FabricAuthority.ts:191-193).
var ErrNodeIDChanged = errors.New("commissioner: cannot rotate the NOC because the node id changed")

// rotate is #rotateFabricNocKey (FabricAuthority.ts:181-205): f with a new
// key and a new NOC, once per fabric index and authority. The caller holds
// a.mu.
func (a *FabricAuthority) rotate(ctx context.Context, f *Fabric, random io.Reader) (*Fabric, error) {
	if a.rotated[f.FabricIndex] {
		return f, nil
	}
	noc, err := mattercert.Decode(f.Identity.NOC)
	if err != nil {
		return nil, fmt.Errorf("commissioner: rotate NOC: %w", err)
	}
	if noc.Subject.NodeID() != f.RootNodeID {
		return nil, fmt.Errorf("%w: fabric %d", ErrNodeIDChanged, f.FabricIndex)
	}
	if random == nil {
		random = rand.Reader
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), random)
	if err != nil {
		return nil, fmt.Errorf("commissioner: key: %w", err)
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return nil, err
	}
	rotated, err := a.replaceNOC(ctx, f, noc.Subject, pub, key, nil)
	if err != nil {
		return nil, fmt.Errorf("commissioner: rotate NOC: %w", err)
	}
	a.rotated[f.FabricIndex] = true
	a.log.InfoContext(ctx, "matter.controller.fabric.noc_rotated", slog.Int("fabric_index", int(f.FabricIndex)))
	return rotated, nil
}
