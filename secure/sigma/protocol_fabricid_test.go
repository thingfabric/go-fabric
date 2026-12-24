// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package sigma

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// fabricIDVerifier wraps the round-trip testVerifier and overrides the
// peer identity's fabric-id (or fails Verify with err), so the
// responder's Sigma3 fabric-id binding can be exercised in isolation.
type fabricIDVerifier struct {
	testVerifier
	fabricID datatype.FabricID
	err      error
}

func (f fabricIDVerifier) Verify(noc, icac []byte) (PeerIdentity, error) {
	if f.err != nil {
		return PeerIdentity{}, f.err
	}
	id, err := f.testVerifier.Verify(noc, icac)
	id.FabricID = f.fabricID
	return id, err
}

// runSigma3WithResponderVerifier drives an honest CASE round-trip where
// the responder uses respVerifier and returns the responder's ProcessSigma3
// error. The responder identity is scoped to respFabricID.
func runSigma3WithResponderVerifier(t *testing.T, respFabricID datatype.FabricID, respVerifier PeerVerifier) error {
	t.Helper()
	ipk := fabricIPK()
	initID := newTestIdentity(t, 0xAAAA, respFabricID, ipk)
	respID := newTestIdentity(t, 0xBBBB, respFabricID, ipk)

	initiator := newFixtureInitiator(t, initID, testVerifier{}, 0x1001)
	responder := NewResponder(ResponderConfig{Identity: respID, Verifier: respVerifier, SessionID: 0x2001})

	sigma1Bytes, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	sigma2, err := sigma2Of(responder.ProcessSigma1(sigma1Bytes))
	if err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}
	sigma3Bytes, err := initiator.ProcessSigma2Bytes(sigma2.Marshal())
	if err != nil {
		t.Fatalf("ProcessSigma2: %v", err)
	}
	_, err = responder.ProcessSigma3(sigma3Bytes)
	return err
}

// TestProcessSigma3_FabricIDMatch_Succeeds asserts that an honest
// round-trip completes when the peer NOC subject fabric-id matches the
// responder-selected fabric. Mirrors matter.js CaseServer.ts:313-315, the
// `fabric.fabricId !== peerFabricId` check a matching fabricId passes on
// its way to session creation.
func TestProcessSigma3_FabricIDMatch_Succeeds(t *testing.T) {
	err := runSigma3WithResponderVerifier(t, 0x2A, fabricIDVerifier{fabricID: 0x2A})
	if err != nil {
		t.Fatalf("ProcessSigma3 with matching fabric-id: %v, want nil", err)
	}
}

// TestProcessSigma3_FabricIDMismatch_Rejected asserts that the
// responder rejects a peer whose NOC subject fabric-id differs from the
// responder-selected fabric, even though the NOC chain verifies. This
// is the defense-in-depth check matter.js applies at
// CaseServer.ts:313-315 at effbe2151 (`fabric.fabricId !== peerFabricId`).
func TestProcessSigma3_FabricIDMismatch_Rejected(t *testing.T) {
	err := runSigma3WithResponderVerifier(t, 0x2A, fabricIDVerifier{fabricID: 0x2B})
	if !errors.Is(err, ErrFabricIDMismatch) {
		t.Fatalf("ProcessSigma3 with mismatched fabric-id: err = %v, want ErrFabricIDMismatch", err)
	}
}

// TestProcessSigma3_UnreadableSubject_Rejected confirms that a verifier
// which cannot read the peer's subject in full — here the CATs —
// fails the handshake: an unreadable subject is an error of Verify, and
// no part of it reaches the session. matter.js reads the subject from one
// decode (Noc.fromTlv, CaseServer.ts:308-311).
func TestProcessSigma3_UnreadableSubject_Rejected(t *testing.T) {
	errCATs := errors.New("NOC subject: CASE Authenticated Tag unreadable")
	err := runSigma3WithResponderVerifier(t, 0x2A, fabricIDVerifier{fabricID: 0x2A, err: errCATs})
	if !errors.Is(err, ErrSignatureInvalid) || !errors.Is(err, errCATs) {
		t.Fatalf("ProcessSigma3 with an unreadable subject: err = %v, want ErrSignatureInvalid wrapping the verifier's error", err)
	}
}
