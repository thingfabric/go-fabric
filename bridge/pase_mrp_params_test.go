// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// buildTestPBKDFParamRequestWithMRP is buildTestPBKDFParamRequest plus
// an InitiatorSessionParams (tag 5) nested structure carrying idle=800,
// active=200, threshold=3000 ms.
func buildTestPBKDFParamRequestWithMRP(t *testing.T, initRand []byte) []byte {
	t.Helper()
	if len(initRand) != spake2.PBKDFRandomSize {
		t.Fatalf("initRand must be %d bytes", spake2.PBKDFRandomSize)
	}
	out := make([]byte, 0, 32)
	out = append(
		out,
		0x15,                                     // anonymous Structure
		0x30, 0x01, byte(spake2.PBKDFRandomSize), // [1] octet-string len=32
	)
	out = append(out, initRand...)
	out = append(
		out,
		0x25, 0x02, 0x2A, 0x00, // [2] uint16 42
		0x25, 0x03, 0x00, 0x00, // [3] uint16 0
		0x28, 0x04, // [4] bool false
		// [5] Structure { [1]:u16 800, [2]:u16 200, [3]:u16 3000 }
		0x35, 0x05,
		0x25, 0x01, 0x20, 0x03, // [1] uint16 800 (0x0320)
		0x25, 0x02, 0xC8, 0x00, // [2] uint16 200 (0x00C8)
		0x25, 0x03, 0xB8, 0x0B, // [3] uint16 3000 (0x0BB8)
		0x18, // end of MRP struct
		0x18, // end of top struct
	)
	return out
}

// TestPaseAdapter_DecodesInitiatorMRPParams verifies the commissioner's
// InitiatorSessionParams (PBKDFParamRequest tag 5) is decoded and retained
// on the adapter for the session opener. Mirrors matter.js
// PaseServer.ts:145 (initiatorSessionParams) and PaseServer.ts:160-163
// (session.timingParameters).
func TestPaseAdapter_DecodesInitiatorMRPParams(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterOn(nil)
	a.setPBKDFParams(1000, []byte("SPAKE2P Key Salt"), 1)
	a.rand = fixedRandom{0x11}

	initRand := make([]byte, spake2.PBKDFRandomSize)
	for i := range initRand {
		initRand[i] = 0x22
	}
	if _, err := a.ProcessPBKDFParamRequest(buildTestPBKDFParamRequestWithMRP(t, initRand)); err != nil {
		t.Fatalf("ProcessPBKDFParamRequest: %v", err)
	}
	pm := a.PeerSessionParams()
	if pm == nil {
		t.Fatal("PeerSessionParams nil — tag 5 not decoded")
	}
	if pm.SessionIdleInterval != 800 {
		t.Errorf("idle = %d, want 800", pm.SessionIdleInterval)
	}
	if pm.SessionActiveInterval != 200 {
		t.Errorf("active = %d, want 200", pm.SessionActiveInterval)
	}
	if pm.SessionActiveThreshold != 3000 {
		t.Errorf("threshold = %d, want 3000", pm.SessionActiveThreshold)
	}
}

// TestPaseAdapter_AbsentMRPParamsNil verifies a request WITHOUT tag 5
// leaves PeerSessionParams nil (spec-default fallback).
func TestPaseAdapter_AbsentMRPParamsNil(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterOn(nil)
	a.setPBKDFParams(1000, []byte("SPAKE2P Key Salt"), 1)
	a.rand = fixedRandom{0x11}

	initRand := make([]byte, spake2.PBKDFRandomSize)
	for i := range initRand {
		initRand[i] = 0x22
	}
	if _, err := a.ProcessPBKDFParamRequest(buildTestPBKDFParamRequest(t, initRand)); err != nil {
		t.Fatalf("ProcessPBKDFParamRequest: %v", err)
	}
	if pm := a.PeerSessionParams(); pm != nil {
		t.Errorf("PeerSessionParams = %+v, want nil for a request without tag 5", pm)
	}
}

// TestPaseAdapter_EmitsResponderMRPParams verifies the bridge advertises
// its ResponderSessionParams (PBKDFParamResponse tag 5) when configured.
// Mirrors matter.js PaseServer.ts:158.
func TestPaseAdapter_EmitsResponderMRPParams(t *testing.T) {
	t.Parallel()
	a := NewPaseAdapter(PaseConfig{
		Iterations: 1000, Salt: []byte("SPAKE2P Key Salt"), SessionID: 1,
		SessionParameters: &sessionparams.Parameters{
			SessionIdleInterval:    500,
			SessionActiveInterval:  300,
			SessionActiveThreshold: 4000,
		},
	})

	initRand := make([]byte, spake2.PBKDFRandomSize)
	for i := range initRand {
		initRand[i] = 0x22
	}
	_, respBytes, err := replyParts(a.ProcessPBKDFParamRequest(buildTestPBKDFParamRequest(t, initRand)))
	if err != nil {
		t.Fatalf("ProcessPBKDFParamRequest: %v", err)
	}
	resp, derr := spake2.DecodePBKDFParamResponse(respBytes)
	if derr != nil {
		t.Fatalf("DecodePBKDFParamResponse: %v", derr)
	}
	if resp.ResponderSessionParams == nil {
		t.Fatal("ResponderSessionParams absent from PBKDFParamResponse (tag 5 not emitted)")
	}
	if got := resp.ResponderSessionParams; got.SessionIdleInterval != 500 || got.SessionActiveInterval != 300 || got.SessionActiveThreshold != 4000 {
		t.Errorf("responder session params = %+v, want idle 500, active 300, threshold 4000", got)
	}
}

// TestBridge_SingleActivePASE verifies the single-active-PASE claim:
// while one exchange holds the slot a different exchange is refused, the
// same exchange re-claims (retransmit), and release frees it. The expiry
// of a claim is TestPASEClaimHeldUntilItsTimeoutPasses's. Mirrors matter.js
// PaseServer.ts:82-88 (a pairing in progress refuses a new exchange).
func TestBridge_SingleActivePASE(t *testing.T) {
	t.Parallel()
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}

	if !b.claimPaseInFlight(onExchange(0x1111)) {
		t.Fatal("first claim must succeed on an idle slot")
	}
	if b.claimPaseInFlight(onExchange(0x2222)) {
		t.Error("a different exchange must be refused while the slot is held")
	}
	if !b.claimPaseInFlight(onExchange(0x1111)) {
		t.Error("the SAME exchange must re-claim (PBKDFParamRequest retransmit)")
	}
	b.releasePaseInFlight(onExchange(0x1111))
	if !b.claimPaseInFlight(onExchange(0x2222)) {
		t.Error("after release the slot must be free for a new exchange")
	}
}

// TestBridge_SingleActivePASE_ReleaseWrongExchangeIgnored verifies a
// release from a non-owning exchange does not free the slot.
func TestBridge_SingleActivePASE_ReleaseWrongExchangeIgnored(t *testing.T) {
	t.Parallel()
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	if !b.claimPaseInFlight(onExchange(0x1111)) {
		t.Fatal("first claim must succeed")
	}
	b.releasePaseInFlight(onExchange(0x9999)) // not the owner
	if b.claimPaseInFlight(onExchange(0x2222)) {
		t.Error("slot must stay held after a non-owner release")
	}
}

// TestCounter_SecureSessionNoRollover pins the secure-session counter
// contract at the transport layer: NextNoRollover refuses to wrap and
// surfaces ErrCounterExhausted at the ceiling.
func TestCounter_SecureSessionNoRollover(t *testing.T) {
	t.Parallel()
	c := mrp.NewCounterFromSeed(0xFFFFFFFF)
	if _, err := c.NextNoRollover(); err == nil {
		t.Fatal("NextNoRollover at 0xFFFFFFFF must return ErrCounterExhausted")
	}
}
