// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2022 Project CHIP Authors, Apache-2.0.

package core

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// pendingPublicKey is the public key of the CSR New returned.
func pendingPublicKey(t *testing.T, csr []byte) []byte {
	t.Helper()
	pub, err := csrPublicKey(csr)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// keystoreSigns reports whether fabric's signer signs and its signature
// verifies under pub.
func keystoreSigns(t *testing.T, k contract.OperationalKeystore, fabric datatype.FabricIndex, pub []byte) bool {
	t.Helper()
	digest := sha256.Sum256([]byte("Test message"))
	sig, err := k.Signer(fabric).Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		return false
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pub)
	if err != nil {
		t.Fatal(err)
	}
	return ecdsa.VerifyASN1(key, digest[:], sig)
}

// TestStoreKeystore_BasicLifeCycle ports connectedhomeip's
// TestBasicLifeCycle
// (src/crypto/tests/TestPersistentStorageOpKeyStore.cpp:139-306 at 043d5633) step by step onto the default keystore. Left out:
// the steps before Init (TestPersistentStorageOpKeyStore.cpp:147-165; the Go keystore has no Init), the
// storage counts (GetNumKeys, TestPersistentStorageOpKeyStore.cpp:212, TestPersistentStorageOpKeyStore.cpp:242-243, TestPersistentStorageOpKeyStore.cpp:277-278 and those beside the other steps; this keystore writes no
// storage, the server writes its key with the identity row) and Export
// (TestPersistentStorageOpKeyStore.cpp:280-286; the port has none).
func TestStoreKeystore_BasicLifeCycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := newStoreKeystore()
	const fabric, other = datatype.FabricIndex(12), datatype.FabricIndex(13)

	// TestPersistentStorageOpKeyStore.cpp:174-177 — New: a key is pending, none signs for the fabric.
	csr, err := k.New(ctx, fabric)
	if err != nil {
		t.Fatal(err)
	}
	if !k.HasPending(context.Background()) || k.Has(ctx, fabric) {
		t.Fatalf("after New: pending=%v has=%v, want pending only", k.HasPending(context.Background()), k.Has(ctx, fabric))
	}
	replaced := pendingPublicKey(t, csr)

	// TestPersistentStorageOpKeyStore.cpp:184-200 — a second New of the same fabric replaces the key.
	csr, err = k.New(ctx, fabric)
	if err != nil {
		t.Fatal(err)
	}
	pub := pendingPublicKey(t, csr)
	if bytes.Equal(pub, replaced) {
		t.Fatal("a second New of the same fabric kept the key")
	}

	// TestPersistentStorageOpKeyStore.cpp:190-195 — New for another fabric while one is pending fails; the
	// pending key stays.
	if _, err := k.New(ctx, other); !errors.Is(err, contract.ErrKeystoreFabric) {
		t.Fatalf("New for another fabric = %v, want ErrKeystoreFabric", err)
	}
	// NewOpKeypairForFabric with kMaxValidFabricIndex + 1
	// (TestPersistentStorageOpKeyStore.cpp:207-209) — an index over the highest valid one (the undefined
	// index of TestPersistentStorageOpKeyStore.cpp:203-205 is NoFabric here, the target of a CSR for AddNOC).
	if _, err := k.New(ctx, 255); !errors.Is(err, contract.ErrKeystoreFabric) {
		t.Fatalf("New(255) = %v, want ErrKeystoreFabric", err)
	}
	// TestPersistentStorageOpKeyStore.cpp:215-216 — after the errors the earlier key is still pending.
	if !k.HasPending(context.Background()) {
		t.Fatal("a refused New dropped the pending key")
	}

	// TestPersistentStorageOpKeyStore.cpp:218-223 — Activate for the wrong fabric.
	if err := k.Activate(ctx, other, pub); !errors.Is(err, contract.ErrKeystoreFabric) {
		t.Fatalf("Activate for another fabric = %v, want ErrKeystoreFabric", err)
	}
	// TestPersistentStorageOpKeyStore.cpp:225-230 — Activate with the wrong public key (the replaced one).
	if err := k.Activate(ctx, fabric, replaced); !errors.Is(err, contract.ErrKeystorePublicKey) {
		t.Fatalf("Activate with another key = %v, want ErrKeystorePublicKey", err)
	}
	// TestPersistentStorageOpKeyStore.cpp:232-236 — no signature before Activate.
	if keystoreSigns(t, k, fabric, pub) {
		t.Fatal("the pending key signed before Activate")
	}
	// src/crypto/OperationalKeystore.h:114-115 at 043d5633 — Commit before Activate.
	if err := k.Commit(ctx, fabric); !errors.Is(err, contract.ErrKeystoreState) {
		t.Fatalf("Commit before Activate = %v, want ErrKeystoreState", err)
	}

	// TestPersistentStorageOpKeyStore.cpp:238-246 — Activate: the fabric has a key now.
	if err := k.Activate(ctx, fabric, pub); err != nil {
		t.Fatal(err)
	}
	if !k.Has(ctx, fabric) || !k.HasPending(context.Background()) {
		t.Fatal("after Activate the fabric has no key, or none is pending")
	}
	// TestPersistentStorageOpKeyStore.cpp:248-251 — no signature for another fabric.
	if keystoreSigns(t, k, other, pub) {
		t.Fatal("another fabric signed with the activated key")
	}
	// TestPersistentStorageOpKeyStore.cpp:253-263 — the signature is the activated key's, not the replaced one's.
	if !keystoreSigns(t, k, fabric, pub) || keystoreSigns(t, k, fabric, replaced) {
		t.Fatal("the signature is not the activated key's")
	}

	// TestPersistentStorageOpKeyStore.cpp:265-270 — Commit for the wrong fabric fails; the key stays pending.
	if err := k.Commit(ctx, other); !errors.Is(err, contract.ErrKeystoreFabric) {
		t.Fatalf("Commit for another fabric = %v, want ErrKeystoreFabric", err)
	}
	if !k.HasPending(context.Background()) {
		t.Fatal("a refused Commit dropped the pending key")
	}
	// TestPersistentStorageOpKeyStore.cpp:272-278 — Commit: nothing pending, the fabric keeps its key.
	if err := k.Commit(ctx, fabric); err != nil {
		t.Fatal(err)
	}
	if k.HasPending(context.Background()) || !k.Has(ctx, fabric) {
		t.Fatal("after Commit a key is pending or the fabric has none")
	}
	// TestPersistentStorageOpKeyStore.cpp:288-295 — the committed key is the formerly pending one.
	if !keystoreSigns(t, k, fabric, pub) {
		t.Fatal("the committed key does not sign")
	}

	// src/crypto/OperationalKeystore.h:179-180 — a pending key activated after the
	// commit signs until RevertPending, then the committed key again.
	csr, err = k.New(ctx, fabric)
	if err != nil {
		t.Fatal(err)
	}
	next := pendingPublicKey(t, csr)
	if err := k.Activate(ctx, fabric, next); err != nil {
		t.Fatal(err)
	}
	if !keystoreSigns(t, k, fabric, next) {
		t.Fatal("the activated pending key does not take precedence over the committed one")
	}
	k.RevertPending(ctx)
	k.RevertPending(ctx) // a no-op, without an error channel (OperationalKeystore.h:184-186)
	if k.HasPending(context.Background()) || !keystoreSigns(t, k, fabric, pub) {
		t.Fatal("after RevertPending the committed key does not sign again")
	}

	// TestPersistentStorageOpKeyStore.cpp:297-303 — Remove: nothing left.
	if err := k.Remove(ctx, fabric); err != nil {
		t.Fatal(err)
	}
	if k.HasPending(context.Background()) || k.Has(ctx, fabric) || keystoreSigns(t, k, fabric, pub) {
		t.Fatal("a removed fabric still has a key")
	}
	if err := k.Remove(ctx, fabric); !errors.Is(err, contract.ErrKeystoreFabric) {
		t.Fatalf("Remove of a fabric without a key = %v, want ErrKeystoreFabric", err)
	}
}

// TestStoreKeystore_AddNOCBindsAPendingKeyDrawnForNoFabric: the key a
// CSRRequest for AddNOC draws names no fabric (its index is the store's
// to assign); Activate binds it, and a second New for a fabric then fails
// as one for another fabric.
func TestStoreKeystore_AddNOCBindsAPendingKeyDrawnForNoFabric(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k := newStoreKeystore()
	csr, err := k.New(ctx, datatype.NoFabric)
	if err != nil {
		t.Fatal(err)
	}
	pub := pendingPublicKey(t, csr)
	if _, err := k.New(ctx, 3); !errors.Is(err, contract.ErrKeystoreFabric) {
		t.Fatalf("New(3) while a key for NoFabric is pending = %v, want ErrKeystoreFabric", err)
	}
	if err := k.Activate(ctx, datatype.NoFabric, pub); !errors.Is(err, contract.ErrKeystoreFabric) {
		t.Fatalf("Activate(NoFabric) = %v, want ErrKeystoreFabric", err)
	}
	if err := k.Activate(ctx, 3, pub); err != nil {
		t.Fatal(err)
	}
	if err := k.Activate(ctx, 4, pub); !errors.Is(err, contract.ErrKeystoreFabric) {
		t.Fatalf("Activate of a bound key for another fabric = %v, want ErrKeystoreFabric", err)
	}
	if !keystoreSigns(t, k, 3, pub) || k.storedKey() == nil {
		t.Fatal("the bound key does not sign, or has no stored form")
	}
}
