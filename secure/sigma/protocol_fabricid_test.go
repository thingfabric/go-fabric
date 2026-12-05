// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package sigma

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// fabricIDVerifier wraps the round-trip testVerifier and adds the
// optional [PeerFabricIDExtractor] surface, returning a configured
// fabric-id (and optional error) so the responder's Sigma3 fabric-id
// binding can be exercised in isolation.
type fabricIDVerifier struct {
	testVerifier
	fabricID datatype.FabricID
	err      error
}

func (f fabricIDVerifier) PeerFabricIDFromNOC(_ []byte) (datatype.FabricID, error) {
	return f.fabricID, f.err
}

// runSigma3WithResponderVerifier drives an honest CASE round-trip where
// the responder uses respVerifier (which may implement
// [PeerFabricIDExtractor]) and returns the responder's ProcessSigma3
// error. The responder identity is scoped to respFabricID.
func runSigma3WithResponderVerifier(t *testing.T, respFabricID datatype.FabricID, respVerifier PeerVerifier) error {
	t.Helper()
	ipk := fabricIPK()
	initID := newTestIdentity(t, 0xAAAA, respFabricID, ipk)
	respID := newTestIdentity(t, 0xBBBB, respFabricID, ipk)

	initiator := NewInitiator(initID, testVerifier{}, 0x1001, [32]byte{0x01})
	responder := NewResponder(respID, respVerifier, 0x2001)

	sigma1Bytes, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	sigma2, err := responder.ProcessSigma1(sigma1Bytes)
	if err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}
	sigma3Bytes, err := initiator.ProcessSigma2(sigma2)
	if err != nil {
		t.Fatalf("ProcessSigma2: %v", err)
	}
	return responder.ProcessSigma3(sigma3Bytes)
}

// TestProcessSigma3_FabricIDMatch_Succeeds asserts that an honest
// round-trip completes when the peer NOC subject fabric-id matches the
// responder-selected fabric. Mirrors matter.js CaseServer.ts:304 where
// a matching fabricId passes through to session creation.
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
// CaseServer.ts:304-306 (`fabric.fabricId !== peerFabricId`).
func TestProcessSigma3_FabricIDMismatch_Rejected(t *testing.T) {
	err := runSigma3WithResponderVerifier(t, 0x2A, fabricIDVerifier{fabricID: 0x2B})
	if !errors.Is(err, ErrFabricIDMismatch) {
		t.Fatalf("ProcessSigma3 with mismatched fabric-id: err = %v, want ErrFabricIDMismatch", err)
	}
}

// TestProcessSigma3_FabricIDExtractorAbsent_FailsClosed confirms that a
// responder with an identity whose verifier offers no
// [PeerFabricIDExtractor] refuses the handshake instead of skipping the
// fabric binding, and one without a [PeerNodeIDExtractor] refuses it
// instead of opening a session with subject 0. matter.js reads both out
// of the NOC unconditionally (CaseServer.ts:298-307). W1-sec-01.
func TestProcessSigma3_FabricIDExtractorAbsent_FailsClosed(t *testing.T) {
	if err := runSigma3WithResponderVerifier(t, 0x2A, bareVerifier{testVerifier{}}); !errors.Is(err, ErrFabricIDMismatch) {
		t.Fatalf("ProcessSigma3 without fabric-id extractor: %v, want ErrFabricIDMismatch", err)
	}
	if err := runSigma3WithResponderVerifier(t, 0x2A, fabricOnlyVerifier{PeerVerifier: testVerifier{}, fabricID: 0x2A}); !errors.Is(err, ErrPeerIdentityMismatch) {
		t.Fatalf("ProcessSigma3 without node-id extractor: %v, want ErrPeerIdentityMismatch", err)
	}
}

// fabricOnlyVerifier exposes the fabric-id surface and nothing of the
// node id.
type fabricOnlyVerifier struct {
	PeerVerifier
	fabricID datatype.FabricID
}

func (f fabricOnlyVerifier) PeerFabricIDFromNOC(_ []byte) (datatype.FabricID, error) {
	return f.fabricID, nil
}

// TestProcessSigma3_FabricIDExtractorError_Rejected confirms that a
// verifier which exposes the fabric-id surface but cannot read the
// fabric-id out of a NOC it just accepted fails the handshake instead
// of silently skipping the binding. matter.js compares the two
// fabric-ids unconditionally (CaseServer.ts:304-306); a NOC without a
// readable fabric-id is anomalous, not a licence to proceed.
func TestProcessSigma3_FabricIDExtractorError_Rejected(t *testing.T) {
	err := runSigma3WithResponderVerifier(t, 0x2A, fabricIDVerifier{fabricID: 0x99, err: errors.New("no fabric-id")})
	if !errors.Is(err, ErrFabricIDMismatch) {
		t.Fatalf("ProcessSigma3 with erroring fabric-id extractor: err = %v, want ErrFabricIDMismatch", err)
	}
}
