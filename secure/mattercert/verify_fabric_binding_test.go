// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mattercert_test

// Crosses the seam between the production NOC verifier and the CASE
// responder: the chain check in Verify only proves a
// peer NOC links back to the fabric ROOT, so two fabrics provisioned
// from the same root would otherwise accept each other's certificates.
// The binding that stops that lives in the responder and compares the
// fabric-id the production verifier returns, which is what these tests
// drive end-to-end.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// The production verifier is a [sigma.PeerVerifier].
var _ sigma.PeerVerifier = (*mattercert.Verifier)(nil)

// buildNOCForFabric mints a NOC for (nodeID, fabricID) signed directly
// by rootPriv, together with its operational private key.
func buildNOCForFabric(t *testing.T, rootPriv *ecdsa.PrivateKey, nodeID datatype.NodeID, fabricID datatype.FabricID) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	now := nowEpoch()
	raw := buildSignedCert(t, verifyTestCertOpts{
		notBefore:          now - 100,
		notAfter:           0,
		issuerRCACID:       0x0001,
		subjectHasNodeID:   true,
		subjectNodeID:      nodeID,
		subjectHasFabricID: true,
		subjectFabricID:    fabricID,
		pubKey:             marshalPub(priv),
	}, rootPriv)
	return raw, priv
}

// runCaseWithRealCerts drives a full Sigma1/2/3 handshake in which both
// ends carry real Matter NOCs issued by one root and the responder uses
// the production [mattercert.Verifier]. It returns the responder's
// ProcessSigma3 error.
func runCaseWithRealCerts(t *testing.T, responderFabricID, peerFabricID datatype.FabricID) error {
	t.Helper()
	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("root GenerateKey: %v", err)
	}
	verifier, err := mattercert.NewVerifier(marshalPub(rootPriv))
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	respNOC, respPriv := buildNOCForFabric(t, rootPriv, 0xB21D6E, responderFabricID)
	peerNOC, peerPriv := buildNOCForFabric(t, rootPriv, 0xC0FFEE, peerFabricID)

	// Both fabrics share the IPK: this is the insider threat model —
	// without a shared IPK the handshake never reaches Sigma3 at all.
	var ipk [16]byte
	if _, err := rand.Read(ipk[:]); err != nil {
		t.Fatalf("ipk: %v", err)
	}
	respID := &sigma.Identity{NOC: respNOC, Signer: respPriv, NodeID: 0xB21D6E, FabricID: responderFabricID, IPK: ipk}
	peerID := &sigma.Identity{NOC: peerNOC, Signer: peerPriv, NodeID: 0xC0FFEE, FabricID: peerFabricID, IPK: ipk}

	initiator := newFixtureInitiator(t, peerID, verifier, 0x1001)
	responder := sigma.NewResponder(sigma.ResponderConfig{Identity: respID, Verifier: verifier, SessionID: 0x2001})

	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	s2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}
	s3, err := initiator.ProcessSigma2Bytes(s2.Marshal())
	if err != nil {
		t.Fatalf("ProcessSigma2: %v", err)
	}
	_, err = responder.ProcessSigma3(s3)
	return err
}

// TestVerifier_CaseHandshake_SameFabricAccepted is the control case: a
// peer whose NOC subject fabric-id matches the fabric the responder
// signed Sigma2 under completes the handshake.
func TestVerifier_CaseHandshake_SameFabricAccepted(t *testing.T) {
	t.Parallel()
	if err := runCaseWithRealCerts(t, 0xFAB1, 0xFAB1); err != nil {
		t.Fatalf("ProcessSigma3 for a same-fabric peer: %v, want nil", err)
	}
}

// TestVerifier_CaseHandshake_ForeignFabricRejected pins the binding
// itself: a NOC that chains to the same root but is scoped to a
// different fabric must not open a session on this fabric. Mirrors
// matter.js packages/protocol/src/session/case/CaseServer.ts
// (`if (fabric.fabricId !== peerFabricId) throw new UnexpectedDataError`).
func TestVerifier_CaseHandshake_ForeignFabricRejected(t *testing.T) {
	t.Parallel()
	err := runCaseWithRealCerts(t, 0xFAB1, 0xFAB2)
	if !errors.Is(err, sigma.ErrFabricIDMismatch) {
		t.Fatalf("ProcessSigma3 for a foreign-fabric peer: err = %v, want ErrFabricIDMismatch", err)
	}
}

// TestVerifier_Verify_ReturnsSubject pins the identity Verify reads out
// of the NOC it verified — public key, node id, fabric id and CATs from
// the one decode — so a decode-shape change surfaces here rather than as
// a session with the wrong subject.
func TestVerifier_Verify_ReturnsSubject(t *testing.T) {
	t.Parallel()
	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("root GenerateKey: %v", err)
	}
	v, err := mattercert.NewVerifier(marshalPub(rootPriv))
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	noc := buildSignedCert(t, verifyTestCertOpts{
		notBefore:          nowEpoch() - 100,
		issuerRCACID:       0x0001,
		subjectHasNodeID:   true,
		subjectNodeID:      0xC0FFEE,
		subjectHasFabricID: true,
		subjectFabricID:    0xFAB7,
		subjectCATs:        []uint32{0xABCD0001, 0x12340002},
		pubKey:             marshalPub(priv),
	}, rootPriv)

	id, err := v.Verify(noc, nil)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if id.NodeID != 0xC0FFEE || id.FabricID != 0xFAB7 {
		t.Fatalf("Verify subject = node %#x fabric %#x, want 0xC0FFEE / 0xFAB7", id.NodeID, id.FabricID)
	}
	if !slices.Equal(id.CATs, []uint32{0xABCD0001, 0x12340002}) {
		t.Fatalf("Verify CATs = %#x, want [0xABCD0001 0x12340002]", id.CATs)
	}
	if id.PublicKey == nil || !id.PublicKey.Equal(&priv.PublicKey) {
		t.Fatal("Verify public key is not the NOC's")
	}
	if _, err := v.Verify([]byte{0x00}, nil); err == nil {
		t.Error("Verify on undecodable bytes returned nil error")
	}
}

// sigma2Of is the full handshake's reply of a [sigma.Responder.ProcessSigma1]
// step: its Sigma2, or an error when the step failed or took the
// resumption fast path.
func sigma2Of(res sigma.Sigma1ProcessResult, err error) (sigma.Sigma2, error) {
	if err != nil {
		return sigma.Sigma2{}, err
	}
	if res.Sigma2 == nil {
		return sigma.Sigma2{}, errors.New("test: the Sigma1 took the resumption fast path")
	}
	return *res.Sigma2, nil
}
