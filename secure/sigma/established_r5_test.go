// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"bytes"
	"errors"
	"testing"
)

// TestProcessSigma3EstablishedReturnsTheStepsSession (R5-sec-5101): the
// Sigma3 that finishes the handshake returns its session as a value of its
// own — the keys, ids, peer and record material the accessors report at
// that step, copies a caller may keep — and the accepted retransmission of
// that Sigma3 returns none, with [ErrSigma3Retransmitted].
func TestProcessSigma3EstablishedReturnsTheStepsSession(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	initiator := f.initiator(t, 0x1111, nil)
	responder := f.responder(0x2222, nil)
	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	sigma2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	s3, err := initiator.ProcessSigma2Bytes(sigma2.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	est, err := responder.ProcessSigma3(s3)
	if err != nil || est == nil {
		t.Fatalf("ProcessSigma3: %v, %v", est, err)
	}
	keys, _ := responder.sessionKeysForTest()
	fi, nid, ok := responder.identityForTest()
	params, paramsOK := responder.peerParamsForTest()
	if est.Keys != keys || est.SessionID != responder.sessionIDForTest() || est.PeerSessionID != 0x1111 ||
		est.PeerNodeID != responder.peerNodeIDForTest() || est.FabricIndex != fi || est.LocalNodeID != nid || est.IdentityOK != ok ||
		est.PeerSessionParams != params || est.PeerSessionParamsOK != paramsOK || est.Resume.Resumed {
		t.Fatalf("the value %+v is not the step's session", est)
	}
	if !bytes.Equal(est.SharedSecret, responder.ecdhSharedSecretForTest()) || !bytes.Equal(est.ResumptionID, responder.resumptionIDForTest()) {
		t.Fatal("the value's record material is not the step's")
	}
	est.SharedSecret[0] ^= 0xFF
	est.ResumptionID[0] ^= 0xFF
	if bytes.Equal(est.SharedSecret, responder.ecdhSharedSecretForTest()) || bytes.Equal(est.ResumptionID, responder.resumptionIDForTest()) {
		t.Fatal("the value shares its slices with the responder")
	}
	again, err := responder.ProcessSigma3(s3)
	if !errors.Is(err, ErrSigma3Retransmitted) || again != nil {
		t.Fatalf("the finishing Sigma3 again: %v, %v; want no value and ErrSigma3Retransmitted", again, err)
	}
}

// TestSigma3RetransmissionIsTheSentinelAndChangesNothing (review finding
// #73): every repeat of the bytes of the Sigma3 that finished the handshake
// is accepted with [ErrSigma3Retransmitted] and no session value — not as a
// success with none — and leaves the finished handshake as it was, so a
// caller acknowledges each repeat again and installs nothing.
func TestSigma3RetransmissionIsTheSentinelAndChangesNothing(t *testing.T) {
	t.Parallel()
	f := newPeerFixture(t)
	initiator := f.initiator(t, 0x1111, nil)
	responder := f.responder(0x2222, nil)
	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	sigma2, err := sigma2Of(responder.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	s3, err := initiator.ProcessSigma2Bytes(sigma2.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	est, err := responder.ProcessSigma3(s3)
	if err != nil || est == nil {
		t.Fatalf("ProcessSigma3: %v, %v", est, err)
	}
	for i := range 3 {
		again, err := responder.ProcessSigma3(s3)
		if !errors.Is(err, ErrSigma3Retransmitted) || again != nil {
			t.Fatalf("repeat %d: %v, %v; want no value and ErrSigma3Retransmitted", i, again, err)
		}
		if errors.Is(err, ErrSessionState) {
			t.Fatalf("repeat %d: the sentinel is a refusal (%v)", i, err)
		}
	}
	keys, ok := responder.sessionKeysForTest()
	if !ok || keys != est.Keys || responder.sessionIDForTest() != est.SessionID || responder.peerNodeIDForTest() != est.PeerNodeID ||
		!bytes.Equal(responder.ecdhSharedSecretForTest(), est.SharedSecret) {
		t.Fatal("a retransmitted Sigma3 changed the finished handshake")
	}
	// Bytes other than the finishing Sigma3's stay a refusal.
	other := append([]byte(nil), s3...)
	other[len(other)-1] ^= 0xFF
	if _, err := responder.ProcessSigma3(other); !errors.Is(err, ErrSessionState) || errors.Is(err, ErrSigma3Retransmitted) {
		t.Fatalf("another Sigma3 after the handshake: %v, want ErrSessionState", err)
	}
}
