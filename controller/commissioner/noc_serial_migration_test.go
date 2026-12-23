// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

// Issue 693: a stored NOC issued before v0.34.0 with a certificate id of
// 128–255 carries the TLV serial 80 (the bare magnitude, as matter.js's
// CA writes it) and is signed over the TBS with 02 02 00 80. The
// controller keeps starting and comes out with a canonical NOC.
// BD-Matter-CertSerialIsDERIntegerContent.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"testing"

	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// storeLegacyNOC replaces the NOC of the fabric mem holds by the same NOC
// with the TLV serial 80, signed by the root over the TBS with serial
// 00 80 — what go-fabric's CA issued for id 128 before the fix — and
// returns it.
func storeLegacyNOC(t *testing.T, mem *ca.MemoryStore) []byte {
	t.Helper()
	st, ok, err := mem.Load(context.Background())
	if err != nil || !ok || st.RootKeyPair == nil {
		t.Fatalf("CA record: %v (%v)", err, ok)
	}
	rootKey, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), st.RootKeyPair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok, err := mem.LoadFabric(context.Background())
	if err != nil || !ok {
		t.Fatalf("fabric record: %v (%v)", err, ok)
	}
	c, err := mattercert.Decode(rec.NOC)
	if err != nil {
		t.Fatal(err)
	}
	c.SerialNumber = []byte{0x00, 0x80}
	tbs, err := mattercert.TBSToDER(c) // the TBS matter.js and the old CA signed
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(tbs)
	r, s, err := ecdsa.Sign(rand.Reader, rootKey, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	c.SerialNumber = []byte{0x80}
	c.Signature = append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	legacy, err := mattercert.Encode(c)
	if err != nil {
		t.Fatal(err)
	}
	rec.NOC = legacy
	if err := mem.SaveFabric(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	return legacy
}

// assertCanonicalNOC checks f's NOC: canonical serial, verifies under the
// CA, is the stored one, and is for pub.
func assertCanonicalNOC(t *testing.T, authority *ca.CA, mem *ca.MemoryStore, f *Fabric, legacy, pub []byte) {
	t.Helper()
	if bytes.Equal(f.Identity.NOC, legacy) {
		t.Fatal("the legacy NOC was kept")
	}
	noc, err := mattercert.Decode(f.Identity.NOC)
	if err != nil {
		t.Fatal(err)
	}
	if !mattercert.SerialNumberIsCanonical(noc.SerialNumber) {
		t.Fatalf("serial %x is not canonical", noc.SerialNumber)
	}
	if pub != nil && !bytes.Equal(noc.PublicKey, pub) {
		t.Fatal("the NOC is for another key")
	}
	if _, err := authority.Verifier().Verify(f.Identity.NOC, authority.ICACCert()); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if rec, _, _ := mem.LoadFabric(context.Background()); !bytes.Equal(rec.NOC, f.Identity.NOC) {
		t.Fatal("the new NOC was not saved")
	}
}

func TestStoredNOCWithNonCanonicalSerialIsReplaced(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, signer *opSigner) (*ca.CA, *ca.MemoryStore, FabricConfig, []byte) {
		t.Helper()
		mem := &ca.MemoryStore{}
		authority, err := ca.New(context.Background(), ca.Config{Store: mem})
		if err != nil {
			t.Fatal(err)
		}
		cfg := FabricConfig{FabricID: testFabricID, RootNodeID: controllerNodeID, VendorID: 0xFFF1, Store: mem, CATs: []uint32{0x00010001}}
		if signer != nil {
			cfg.OperationalSigner = signer
		}
		if _, err := NewFabric(context.Background(), authority, cfg); err != nil {
			t.Fatal(err)
		}
		legacy := storeLegacyNOC(t, mem)
		// The legacy NOC still verifies here (VerifySignature's
		// matter.js-form attempt), so checkStoredNOC lets the fabric load.
		if _, err := authority.Verifier().Verify(legacy, authority.ICACCert()); err != nil {
			t.Fatalf("the legacy NOC does not verify: %v", err)
		}
		return authority, mem, FabricConfig{Store: mem, OperationalSigner: cfg.OperationalSigner}, legacy
	}
	nocKey := func(t *testing.T, noc []byte) []byte {
		t.Helper()
		c, err := mattercert.Decode(noc)
		if err != nil {
			t.Fatal(err)
		}
		return c.PublicKey
	}
	t.Run("rotated: the controller's own NOC", func(t *testing.T) {
		t.Parallel()
		authority, mem, cfg, legacy := setup(t, nil)
		f, err := NewFabricAuthority(authority, nil).DefaultFabric(context.Background(), cfg, true)
		if err != nil {
			t.Fatalf("DefaultFabric: %v", err)
		}
		assertCanonicalNOC(t, authority, mem, f, legacy, nil)
	})
	t.Run("not rotated: re-issued for the same key", func(t *testing.T) {
		t.Parallel()
		authority, mem, cfg, legacy := setup(t, nil)
		f, err := NewFabricAuthority(authority, nil).DefaultFabric(context.Background(), cfg, false)
		if err != nil {
			t.Fatalf("DefaultFabric: %v", err)
		}
		assertCanonicalNOC(t, authority, mem, f, legacy, nocKey(t, legacy))
		if s := faNOCSubject(t, f); s.FabricID() != testFabricID || s.NodeID() != controllerNodeID || len(s.CASEAuthTags()) != 1 || s.CASEAuthTags()[0] != 0x00010001 {
			t.Fatalf("NOC subject %+v", s)
		}
	})
	t.Run("OperationalSigner: re-issued for the signer's key", func(t *testing.T) {
		t.Parallel()
		s := newOpSigner(t)
		authority, mem, cfg, legacy := setup(t, s)
		f, err := NewFabricAuthority(authority, nil).DefaultFabric(context.Background(), cfg, true)
		if err != nil {
			t.Fatalf("DefaultFabric: %v", err)
		}
		pub, _ := s.key.PublicKey.Bytes()
		assertCanonicalNOC(t, authority, mem, f, legacy, pub)
		if f.Identity.Signer != s || f.key != nil {
			t.Fatal("the identity is not the signer's")
		}
		if rec, _, _ := mem.LoadFabric(context.Background()); rec.KeyRef != "kms:op" || len(rec.KeyPair.PrivateKey) != 0 {
			t.Fatalf("record %+v", rec)
		}
		// A canonical NOC is kept as it is.
		again, err := NewFabricAuthority(authority, nil).DefaultFabric(context.Background(), cfg, true)
		if err != nil || !bytes.Equal(again.Identity.NOC, f.Identity.NOC) {
			t.Fatalf("a canonical NOC was re-issued: %v", err)
		}
	})
}
