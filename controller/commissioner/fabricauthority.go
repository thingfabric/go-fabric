// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// FabricAuthority is the authority over the fabrics one CA controls —
// matter.js FabricAuthority (packages/protocol/src/fabric/FabricAuthority.ts:49-207
// at effbe2151): it creates a fabric ([FabricAuthority.CreateFabric]),
// returns the default one ([FabricAuthority.DefaultFabric]), which rotates
// a stored fabric's operational key once per authority — once per runtime
// — and reports every fabric it creates ([FabricAuthority.OnFabricAdded]).
// It is safe for concurrent use.
//
// matter.js's FabricManager holds several fabrics under one authority; a Go
// controller keeps one in its ca.FabricStore, so the authority works on
// the fabric of FabricConfig.Store. FabricBuilder (the builder the
// rotation's new fabric comes from, FabricBuilder.updateOperationalCert)
// is [FabricAuthority.DefaultFabric]'s own step here.
type FabricAuthority struct {
	ca  *ca.CA
	log *slog.Logger

	// mu guards the maps below and is never held across a signer or a
	// store; rotateMu serialises the rotations, which reach both (review
	// II, R2-P6-conc-1858 (c), ADR 0026 P6).
	mu       sync.Mutex
	rotateMu sync.Mutex
	rotated  map[datatype.FabricIndex]bool // #rotatedFabricIndices (FabricAuthority.ts:57)
	added    map[int]func(context.Context, *Fabric)
	nextObs  int
}

// NewFabricAuthority returns the authority of c; a nil logger discards.
func NewFabricAuthority(c *ca.CA, log *slog.Logger) *FabricAuthority {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &FabricAuthority{ca: c, log: log, rotated: map[datatype.FabricIndex]bool{}, added: map[int]func(context.Context, *Fabric){}}
}

// CA is the authority's certificate authority (FabricAuthority.ts:80-82).
func (a *FabricAuthority) CA() *ca.CA { return a.ca }

// OnFabricAdded calls fn with every fabric [FabricAuthority.CreateFabric]
// creates, after it was persisted — the fabricAdded observable
// (FabricAuthority.ts:119-121, :176) — until the returned function is called. ctx is
// CreateFabric's without its cancellation: the fabric is persisted when fn
// runs.
func (a *FabricAuthority) OnFabricAdded(fn func(ctx context.Context, f *Fabric)) (unsubscribe func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	id := a.nextObs
	a.nextObs++
	a.added[id] = fn
	return func() {
		a.mu.Lock()
		delete(a.added, id)
		a.mu.Unlock()
	}
}

// CreateFabric mints a new fabric under the authority's CA and saves it in
// cfg.Store — createFabric (FabricAuthority.ts:130-179): our node id, the IPK, the admin
// vendor id (reserved ones refused), the label, the NOC; then
// fabricAdded. A store that holds a fabric already is an error and keeps
// its record: the store holds one fabric, and replacing it would drop the
// key, NOC and IPK every node commissioned before trusts. Replacing a
// fabric is erasing the controller's state first (review II,
// R2-P6-api-1859, owner decision 191).
func (a *FabricAuthority) CreateFabric(ctx context.Context, cfg FabricConfig) (*Fabric, error) {
	store := cfg.Store
	if store != nil {
		_, found, err := store.LoadFabric(ctx)
		if err != nil {
			return nil, fmt.Errorf("commissioner: load fabric: %w", err)
		}
		if found {
			return nil, errFabricExists
		}
	}
	cfg.Store = nil
	f, err := newFabric(ctx, a.ca, cfg)
	if err != nil {
		return nil, err
	}
	f.store = store
	if store != nil {
		if err := store.SaveFabric(ctx, fabricRecord(f, a.ca)); err != nil {
			return nil, fmt.Errorf("commissioner: save fabric: %w", err)
		}
	}
	a.log.DebugContext(ctx, "matter.controller.fabric.created", slog.Int("fabric_index", int(f.FabricIndex)))
	a.mu.Lock()
	fns := make([]func(context.Context, *Fabric), 0, len(a.added))
	for _, id := range slices.Sorted(maps.Keys(a.added)) { // in the order they were added
		fns = append(fns, a.added[id])
	}
	a.mu.Unlock()
	notifyCtx := context.WithoutCancel(ctx)
	for _, fn := range fns {
		fn(notifyCtx, f)
	}
	return f, nil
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
func (a *FabricAuthority) DefaultFabric(ctx context.Context, cfg FabricConfig, rotateNOC bool) (*Fabric, error) {
	if cfg.Store == nil {
		return a.CreateFabric(ctx, cfg)
	}
	_, found, err := cfg.Store.LoadFabric(ctx)
	if err != nil {
		return nil, fmt.Errorf("commissioner: load fabric: %w", err)
	}
	if !found {
		return a.CreateFabric(ctx, cfg)
	}
	label := cfg.Label
	if cfg.Logger == nil {
		cfg.Logger = a.log // the load's warnings go through the authority's logger
	}
	f, err := NewFabric(ctx, a.ca, cfg)
	if err != nil {
		return nil, err
	}
	if rotateNOC && cfg.OperationalSigner == nil {
		if f, err = a.rotate(ctx, f, cfg); err != nil {
			return nil, err
		}
	} else if f, err = a.reissueNonCanonicalNOC(ctx, f, cfg); err != nil {
		return nil, err
	}
	if label != "" && f.CurrentLabel() != label {
		if err := f.SetLabel(ctx, label); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// reissueNonCanonicalNOC returns f unchanged when its NOC's serial is
// canonical DER (mattercert.SerialNumberIsCanonical), and otherwise f with
// a new NOC from the CA for the same key, fabric id, node id and CASE
// Authenticated Tags, saved over the old record. The old NOC verifies
// here (mattercert.VerifySignature's matter.js-form attempt) but not on a
// CHIP-SDK node (issue 693).
func (a *FabricAuthority) reissueNonCanonicalNOC(ctx context.Context, f *Fabric, cfg FabricConfig) (*Fabric, error) {
	noc, err := mattercert.Decode(f.Identity.NOC)
	if err != nil {
		return nil, fmt.Errorf("commissioner: reissue NOC: %w", err)
	}
	if mattercert.SerialNumberIsCanonical(noc.SerialNumber) {
		return f, nil
	}
	subject := noc.Subject
	newNOC, err := a.ca.GenerateNOC(ctx, noc.PublicKey, subject.MatterFabricID, subject.MatterNodeID, slices.Clone(subject.CASEAuthTags))
	if err != nil {
		return nil, fmt.Errorf("commissioner: reissue NOC: %w", err)
	}
	bcfg := FabricConfig{
		FabricID: f.FabricID, RootNodeID: f.RootNodeID, VendorID: f.RootVendorID,
		Label: f.CurrentLabel(), FabricIndex: f.FabricIndex, OperationalSigner: cfg.OperationalSigner, Logger: a.log,
	}
	reissued, err := buildFabric(a.ca, bcfg, f.IPK, f.key, newNOC)
	if err != nil {
		return nil, err
	}
	reissued.store = f.store
	if f.store != nil {
		if err := f.store.SaveFabric(ctx, fabricRecord(reissued, a.ca)); err != nil {
			return nil, fmt.Errorf("commissioner: save fabric: %w", err)
		}
	}
	a.log.WarnContext(ctx, "matter.controller.fabric.noc_reissued",
		slog.Int("fabric_index", int(f.FabricIndex)), slog.String("serial", hex.EncodeToString(noc.SerialNumber)),
		slog.String("reason", "the NOC's serial is not canonical DER and does not verify on CHIP-SDK nodes"))
	return reissued, nil
}

// errFabricExists is CreateFabric on a store that holds a fabric.
var errFabricExists = errors.New("commissioner: the store holds a fabric already; CreateFabric does not replace it")

// ErrNodeIDChanged is a stored fabric whose NOC names another node than
// the fabric's root node id: its key cannot be rotated (FabricAuthority.ts:191-193).
var ErrNodeIDChanged = errors.New("commissioner: cannot rotate the NOC because the node id changed")

// rotate is #rotateFabricNocKey (FabricAuthority.ts:181-205): once per fabric index and
// authority.
func (a *FabricAuthority) rotate(ctx context.Context, f *Fabric, cfg FabricConfig) (*Fabric, error) {
	a.rotateMu.Lock()
	defer a.rotateMu.Unlock()
	a.mu.Lock()
	done := a.rotated[f.FabricIndex]
	a.mu.Unlock()
	if done {
		return f, nil
	}
	noc, err := mattercert.Decode(f.Identity.NOC)
	if err != nil {
		return nil, fmt.Errorf("commissioner: rotate NOC: %w", err)
	}
	subject := noc.Subject
	if subject.MatterNodeID != f.RootNodeID {
		return nil, fmt.Errorf("%w: fabric %d", ErrNodeIDChanged, f.FabricIndex)
	}
	random := cfg.Rand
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
	newNOC, err := a.ca.GenerateNOC(ctx, pub, subject.MatterFabricID, subject.MatterNodeID, slices.Clone(subject.CASEAuthTags))
	if err != nil {
		return nil, err
	}
	bcfg := FabricConfig{
		FabricID: subject.MatterFabricID, RootNodeID: f.RootNodeID, VendorID: f.RootVendorID,
		Label: f.CurrentLabel(), FabricIndex: f.FabricIndex, Logger: a.log,
	}
	rotated, err := buildFabric(a.ca, bcfg, f.IPK, key, newNOC)
	if err != nil {
		return nil, err
	}
	rotated.store = f.store
	if f.store != nil {
		if err := f.store.SaveFabric(ctx, fabricRecord(rotated, a.ca)); err != nil {
			return nil, fmt.Errorf("commissioner: save fabric: %w", err)
		}
	}
	a.log.InfoContext(ctx, "matter.controller.fabric.noc_rotated", slog.Int("fabric_index", int(f.FabricIndex)))
	a.mu.Lock()
	a.rotated[f.FabricIndex] = true
	a.mu.Unlock()
	return rotated, nil
}
