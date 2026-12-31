// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Vendor ID Verification: a port of connectedhomeip
// src/credentials/tests/jcm/TestVendorIdVerificationClient.cpp at 043d5633,
// by meaning. chip's TestVendorIDVerificationDataModel (TestVendorIdVerificationClient.cpp:53-121) signs on
// the JF-B fabric of the messaging context; here jfFabric is a 3-tier
// fabric (RCAC, ICAC, NOC) of controller/ca and signer answers
// SignVIDVerificationRequest with that fabric's operational key over the
// session's attestation challenge. Of chip's 13 cases the 9 TEST_F are
// ported; the 4 VendorIdVerificationClientLiveness TESTs (TestVendorIdVerificationClient.cpp:405-461) pin
// GuardWithLiveness, a C++ lifetime guard with no Go counterpart — a
// verification here runs under its owner's context — and
// TestVerifyVendorIDHonoursContext stands in for them.
package jcm_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/client/jcm"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/attestation"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// jfFabric is a fabric whose administrator holds a NOC under an ICAC.
type jfFabric struct {
	fabricIndex datatype.FabricIndex
	fabricID    datatype.FabricID
	vendorID    datatype.VendorID
	rcac, icac  []byte
	noc         []byte
	key         *ecdsa.PrivateKey
}

const adminCAT uint32 = 0xFFFF_0001

func newJFFabric(t *testing.T, cats ...uint32) *jfFabric {
	t.Helper()
	c, err := ca.New(context.Background(), ca.Config{IntermediateCA: true})
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	f := &jfFabric{fabricIndex: 2, fabricID: 0x0B0B, vendorID: 0xFFF1, rcac: c.RootCert(), icac: c.ICACCert(), key: key}
	if f.noc, err = c.GenerateNOC(context.Background(), pub, f.fabricID, 0x1234, cats); err != nil {
		t.Fatal(err)
	}
	return f
}

// info is the verification information of the fabric (TestVendorIdVerificationClient.cpp:209-215).
func (f *jfFabric) info() jcm.Info {
	return jcm.Info{
		AdminEndpointID: 1, AdminFabricIndex: f.fabricIndex, AdminVendorID: f.vendorID, AdminFabricID: f.fabricID,
		AdminRCAC: append([]byte(nil), f.rcac...), AdminICAC: append([]byte(nil), f.icac...), AdminNOC: append([]byte(nil), f.noc...),
	}
}

// signer is the peer's SignVIDVerificationRequest (TestVendorIdVerificationClient.cpp:67-117): an unknown
// fabric index fails, as FabricTable::SignVIDVerificationRequest does.
type signer struct {
	f           *jfFabric
	attestation []byte
	calls       int
}

func newSigner(f *jfFabric) *signer {
	att := make([]byte, 16)
	_, _ = rand.Read(att)
	return &signer{f: f, attestation: att}
}

var errBadFabricForIndex = errors.New("signer: no fabric for the index")

func (s *signer) SignVIDVerification(ctx context.Context, fabricIndex datatype.FabricIndex, clientChallenge []byte) (opcreds.SignVidVerificationResponse, []byte, error) {
	s.calls++
	if err := ctx.Err(); err != nil {
		return opcreds.SignVidVerificationResponse{}, nil, err
	}
	if fabricIndex != s.f.fabricIndex {
		return opcreds.SignVidVerificationResponse{}, nil, errBadFabricForIndex
	}
	rcac, err := mattercert.Decode(s.f.rcac)
	if err != nil {
		return opcreds.SignVidVerificationResponse{}, nil, err
	}
	tbs, err := attestation.VendorBinding{RootPublicKey: rcac.PublicKey, FabricID: s.f.fabricID, VendorID: s.f.vendorID}.ToBeSigned(clientChallenge, s.attestation, fabricIndex, nil)
	if err != nil {
		return opcreds.SignVidVerificationResponse{}, nil, err
	}
	digest := sha256.Sum256(tbs)
	r, ss, err := ecdsa.Sign(rand.Reader, s.f.key, digest[:])
	if err != nil {
		return opcreds.SignVidVerificationResponse{}, nil, err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	ss.FillBytes(sig[32:])
	return opcreds.SignVidVerificationResponse{FabricIndex: fabricIndex, FabricBindingVersion: attestation.FabricBindingVersion, Signature: sig}, s.attestation, nil
}

// anchor is the test's OnLookupOperationalTrustAnchor (TestVendorIdVerificationClient.cpp:165-182): the
// fabric's root, an invalid one, or none.
func anchor(root []byte, err error) jcm.TrustAnchorLookup {
	return func(context.Context, datatype.VendorID, []byte) ([]byte, error) { return root, err }
}

func verify(t *testing.T, f *jfFabric, info jcm.Info, lookup jcm.TrustAnchorLookup) error {
	t.Helper()
	return jcm.VerifyVendorID(t.Context(), newSigner(f), &info, lookup, nil)
}

// TestVerificationSucceeds is TestVendorIdVerificationClient.cpp:247-259.
func TestVerificationSucceeds(t *testing.T) {
	f := newJFFabric(t, adminCAT)
	if err := verify(t, f, f.info(), anchor(f.rcac, nil)); err != nil {
		t.Fatalf("VerifyVendorID: %v", err)
	}
}

// TestVerificationFailsDueToBadRCAC is TestVendorIdVerificationClient.cpp:261-275.
func TestVerificationFailsDueToBadRCAC(t *testing.T) {
	f := newJFFabric(t)
	info := f.info()
	info.AdminRCAC = []byte("badrcac")
	if err := verify(t, f, info, anchor(f.rcac, nil)); err == nil {
		t.Fatal("a malformed RCAC verified")
	}
}

// TestVerificationFailsDueToBadICAC is TestVendorIdVerificationClient.cpp:277-291.
func TestVerificationFailsDueToBadICAC(t *testing.T) {
	f := newJFFabric(t)
	info := f.info()
	info.AdminICAC = []byte("badicac")
	if err := verify(t, f, info, anchor(f.rcac, nil)); err == nil {
		t.Fatal("a malformed ICAC verified")
	}
}

// TestVerificationFailsDueToBadNOC is TestVendorIdVerificationClient.cpp:293-307.
func TestVerificationFailsDueToBadNOC(t *testing.T) {
	f := newJFFabric(t)
	info := f.info()
	info.AdminNOC = []byte("badnoc")
	if err := verify(t, f, info, anchor(f.rcac, nil)); err == nil {
		t.Fatal("a malformed NOC verified")
	}
}

// TestVerificationFailsDueToBadFabricIndex is TestVendorIdVerificationClient.cpp:309-323: the peer has no
// fabric of that index and refuses to sign.
func TestVerificationFailsDueToBadFabricIndex(t *testing.T) {
	f := newJFFabric(t)
	info := f.info()
	info.AdminFabricIndex = 57 // FabricIndex(12345) truncated, as chip's
	if err := verify(t, f, info, anchor(f.rcac, nil)); !errors.Is(err, errBadFabricForIndex) {
		t.Fatalf("VerifyVendorID = %v, want the signer's refusal", err)
	}
}

// TestVerificationFailsDueToBadFabricId is TestVendorIdVerificationClient.cpp:325-339: the binding message
// names another fabric id, the signature does not verify.
func TestVerificationFailsDueToBadFabricId(t *testing.T) {
	f := newJFFabric(t)
	info := f.info()
	info.AdminFabricID = 12345
	if err := verify(t, f, info, anchor(f.rcac, nil)); !errors.Is(err, jcm.ErrSignature) {
		t.Fatalf("VerifyVendorID = %v, want ErrSignature", err)
	}
}

// TestVerificationFailsForAFabricTheNOCDoesNotName: a peer that states another
// fabric id and signs over it does not verify, for the administrator's NOC
// names its fabric.
func TestVerificationFailsForAFabricTheNOCDoesNotName(t *testing.T) {
	f := newJFFabric(t, adminCAT)
	f.fabricID = 0x0C0C // what the peer states and signs; the NOC was issued for 0x0B0B
	if err := verify(t, f, f.info(), anchor(f.rcac, nil)); !errors.Is(err, jcm.ErrSignature) {
		t.Fatalf("VerifyVendorID = %v, want ErrSignature", err)
	}
}

// TestVerificationFailsDueToBadVendorId is TestVendorIdVerificationClient.cpp:341-355.
func TestVerificationFailsDueToBadVendorId(t *testing.T) {
	f := newJFFabric(t)
	info := f.info()
	info.AdminVendorID = 12345
	if err := verify(t, f, info, anchor(f.rcac, nil)); !errors.Is(err, jcm.ErrSignature) {
		t.Fatalf("VerifyVendorID = %v, want ErrSignature", err)
	}
}

// TestVerificationFailsDueToNoOperationalTrustAnchor is TestVendorIdVerificationClient.cpp:357-371.
func TestVerificationFailsDueToNoOperationalTrustAnchor(t *testing.T) {
	f := newJFFabric(t)
	if err := verify(t, f, f.info(), anchor(nil, jcm.ErrNoTrustAnchor)); !errors.Is(err, jcm.ErrNoTrustAnchor) {
		t.Fatalf("VerifyVendorID = %v, want ErrNoTrustAnchor", err)
	}
}

// TestVerificationFailsDueToInvalidOperationalTrustAnchor is TestVendorIdVerificationClient.cpp:373-387.
func TestVerificationFailsDueToInvalidOperationalTrustAnchor(t *testing.T) {
	f := newJFFabric(t)
	if err := verify(t, f, f.info(), anchor([]byte("root"), nil)); err == nil {
		t.Fatal("an invalid trust anchor verified")
	}
}

// TestVerificationFailsAgainstAnotherRoot: a trust anchor of another
// fabric does not anchor the chain (step 12bii, VendorIdVerificationClient.cpp:116-120).
func TestVerificationFailsAgainstAnotherRoot(t *testing.T) {
	f, other := newJFFabric(t), newJFFabric(t)
	if err := verify(t, f, f.info(), anchor(other.rcac, nil)); err == nil {
		t.Fatal("another fabric's root anchored the chain")
	}
}

// TestVerifyVendorIDHonoursContext stands in for the liveness cases
// (TestVendorIdVerificationClient.cpp:405-461): a verification whose context ended does not complete.
func TestVerifyVendorIDHonoursContext(t *testing.T) {
	f := newJFFabric(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	info := f.info()
	if err := jcm.VerifyVendorID(ctx, newSigner(f), &info, anchor(f.rcac, nil), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyVendorID = %v, want context.Canceled", err)
	}
	if err := jcm.VerifyVendorID(t.Context(), nil, &info, anchor(f.rcac, nil), nil); !errors.Is(err, jcm.ErrNoSession) {
		t.Fatalf("VerifyVendorID without a signer = %v, want ErrNoSession", err)
	}
}
