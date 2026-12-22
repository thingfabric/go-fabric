// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2022 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/crypto/PersistentStorageOperationalKeystore.cpp (connectedhomeip) — pin lifts are followed function by function.

package core

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// storeKeystore is the node's operational keystore when the host brings
// none ([OpcredsConfig.Keystore]): the keys live in the store's identity
// rows (store.IdentityRecord.PrivateKey, sealed when the store seals), as
// before the port existed, and the server writes them there with the rows
// it writes (storedKey). In memory it holds the pending key of the running
// fail-safe and the committed key of every fabric, read from the store
// when the server is constructed — after the start's rollback, so every
// row it reads is committed.
//
// connectedhomeip's PersistentStorageOperationalKeystore keeps the pending
// key in memory only and writes it first in Commit
// (PersistentStorageOperationalKeystore.cpp:262, :297-303 at 043d5633);
// this one keeps the store's behaviour, in which AddNOC and UpdateNOC
// write the key into the pending row, which CommissioningComplete commits
// and the fail-safe's end or a start rolls back with the row.
type storeKeystore struct {
	mu sync.Mutex
	// pending is the key of the running fail-safe; nil when none.
	pending *pendingOpKey
	// committed is the committed key of each fabric.
	committed map[datatype.FabricIndex]*ecdsa.PrivateKey
	// csrBuilder, when set, replaces buildPKCS10CSR: a test's way to fail
	// the CSR build (export_test.go).
	csrBuilder func(*ecdsa.PrivateKey) ([]byte, error)
}

// pendingOpKey is a key New drew: for fabric (NoFabric until an AddNOC's
// Activate binds it), signing once active.
type pendingOpKey struct {
	fabric datatype.FabricIndex
	key    *ecdsa.PrivateKey
	active bool
}

func newStoreKeystore() *storeKeystore {
	return &storeKeystore{committed: make(map[datatype.FabricIndex]*ecdsa.PrivateKey)}
}

// keystoreIdentities is what loading the committed keys reads.
type keystoreIdentities interface {
	ListFabrics(ctx context.Context) ([]store.FabricRecord, error)
	GetIdentity(ctx context.Context, fabricIndex datatype.FabricIndex) (store.IdentityRecord, error)
}

// load reads the committed key of every committed fabric row. A row whose
// key does not read or parse is left out — its fabric has no key, so it
// signs nothing — and reported in the joined error; the others load.
func (k *storeKeystore) load(ctx context.Context, st keystoreIdentities) error {
	fabrics, err := st.ListFabrics(ctx)
	if err != nil {
		return fmt.Errorf("list fabrics: %w", err)
	}
	var errs []error
	for i := range fabrics {
		if fabrics[i].Pending != store.FabricCommitted {
			continue
		}
		if err := k.reload(ctx, st, fabrics[i].FabricIndex); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// reload reads fabric's committed key from its identity row, which the
// caller knows to be committed.
func (k *storeKeystore) reload(ctx context.Context, st keystoreIdentities, fabric datatype.FabricIndex) error {
	id, err := st.GetIdentity(ctx, fabric)
	if err != nil {
		return fmt.Errorf("fabric %d: %w", fabric, err)
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), id.PrivateKey)
	if err != nil {
		return fmt.Errorf("fabric %d: operational key: %w", fabric, err)
	}
	k.mu.Lock()
	k.committed[fabric] = priv
	k.mu.Unlock()
	return nil
}

// storedKey is the pending key as the identity row stores it, the 32-byte
// raw P-256 scalar; nil without a pending key. The server writes it with
// the row of an AddNOC or UpdateNOC: the row is this keystore's storage.
func (k *storeKeystore) storedKey() []byte {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pending == nil {
		return nil
	}
	return encodePrivateKey(k.pending.key)
}

// HasPending implements [contract.OperationalKeystore].
func (k *storeKeystore) HasPending(context.Context) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.pending != nil
}

// Has implements [contract.OperationalKeystore].
func (k *storeKeystore) Has(_ context.Context, fabric datatype.FabricIndex) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.activeLocked(fabric) != nil
}

// activeLocked is the key that signs for fabric: the activated pending
// key, else the committed one. k.mu is held.
func (k *storeKeystore) activeLocked(fabric datatype.FabricIndex) *ecdsa.PrivateKey {
	if p := k.pending; p != nil && p.active && p.fabric == fabric {
		return p.key
	}
	return k.committed[fabric]
}

// New implements [contract.OperationalKeystore]. The pending key it
// replaces goes before the new one is drawn, so a failed draw leaves none.
func (k *storeKeystore) New(_ context.Context, fabric datatype.FabricIndex) ([]byte, error) {
	if fabric != datatype.NoFabric && !fabric.IsValid() {
		return nil, fmt.Errorf("%w: fabric index %d", contract.ErrKeystoreFabric, fabric)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pending != nil && k.pending.fabric != fabric {
		return nil, fmt.Errorf("%w: a key is pending for fabric %d", contract.ErrKeystoreFabric, k.pending.fabric)
	}
	k.pending = nil
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	build := buildPKCS10CSR
	if k.csrBuilder != nil {
		build = k.csrBuilder
	}
	csr, err := build(priv)
	if err != nil {
		return nil, fmt.Errorf("build CSR: %w", err)
	}
	k.pending = &pendingOpKey{fabric: fabric, key: priv}
	return csr, nil
}

// Activate implements [contract.OperationalKeystore].
func (k *storeKeystore) Activate(_ context.Context, fabric datatype.FabricIndex, nocPublicKey []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	p := k.pending
	if p == nil || !fabric.IsValid() || (p.fabric != fabric && p.fabric != datatype.NoFabric) {
		return fmt.Errorf("%w: no pending key for fabric %d", contract.ErrKeystoreFabric, fabric)
	}
	pub, err := p.key.PublicKey.Bytes()
	if err != nil || !bytes.Equal(pub, nocPublicKey) {
		return contract.ErrKeystorePublicKey
	}
	p.fabric, p.active = fabric, true
	return nil
}

// Commit implements [contract.OperationalKeystore]. The store committed
// the key with the row (CommitFabric); this moves it in memory.
func (k *storeKeystore) Commit(_ context.Context, fabric datatype.FabricIndex) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	p := k.pending
	if p == nil || p.fabric != fabric || !fabric.IsValid() {
		return fmt.Errorf("%w: no pending key for fabric %d", contract.ErrKeystoreFabric, fabric)
	}
	if !p.active {
		return fmt.Errorf("%w: the pending key of fabric %d is not activated", contract.ErrKeystoreState, fabric)
	}
	k.committed[fabric] = p.key
	k.pending = nil
	return nil
}

// Remove implements [contract.OperationalKeystore]. The store removes the
// key with the row (RemoveFabric, RollbackFabric).
func (k *storeKeystore) Remove(_ context.Context, fabric datatype.FabricIndex) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	had := false
	if p := k.pending; p != nil && p.fabric == fabric {
		k.pending, had = nil, true
	}
	if _, ok := k.committed[fabric]; ok {
		delete(k.committed, fabric)
		had = true
	}
	if !had {
		return fmt.Errorf("%w: fabric %d", contract.ErrKeystoreFabric, fabric)
	}
	return nil
}

// RevertPending implements [contract.OperationalKeystore].
func (k *storeKeystore) RevertPending(context.Context) {
	k.mu.Lock()
	k.pending = nil
	k.mu.Unlock()
}

// Signer implements [contract.OperationalKeystore].
func (k *storeKeystore) Signer(fabric datatype.FabricIndex) crypto.Signer {
	return keystoreSigner{k: k, fabric: fabric}
}

// keystoreSigner signs with the key active for its fabric at each call.
type keystoreSigner struct {
	k      *storeKeystore
	fabric datatype.FabricIndex
}

func (s keystoreSigner) key() *ecdsa.PrivateKey {
	s.k.mu.Lock()
	defer s.k.mu.Unlock()
	return s.k.activeLocked(s.fabric)
}

// Public returns the active key's public key, nil without one.
func (s keystoreSigner) Public() crypto.PublicKey {
	if priv := s.key(); priv != nil {
		return &priv.PublicKey
	}
	return nil
}

// Sign signs digest with the active key.
func (s keystoreSigner) Sign(rnd io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	priv := s.key()
	if priv == nil {
		return nil, fmt.Errorf("%w: fabric %d", contract.ErrKeystoreFabric, s.fabric)
	}
	return priv.Sign(rnd, digest, opts)
}

// csrPublicKey is the public key a keystore's CSR certifies, as the
// uncompressed P-256 point a NOC carries; the CSR's own signature must
// verify under it, so a CSR the keystore did not sign over that key is
// refused before it reaches a commissioner.
func csrPublicKey(csr []byte) ([]byte, error) {
	req, err := x509.ParseCertificateRequest(csr)
	if err != nil {
		return nil, err
	}
	if err := req.CheckSignature(); err != nil {
		return nil, err
	}
	pub, ok := req.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, errors.New("core: the CSR's key is not a P-256 ECDSA key")
	}
	return pub.Bytes()
}
