// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package sigma

import (
	"testing"

	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// TestPeerSessionParametersFollowSigma1 pins the accessor session-open
// callers copy onto the operational entry: the initiator's MRP hints
// (Sigma1 tag 5, matter.js Sigma1 `initiatorSessionParams`) are reported
// with ok=true only when the initiator supplied them, and read back
// exactly, at their uint32 width.
func TestPeerSessionParametersFollowSigma1(t *testing.T) {
	t.Parallel()
	ipk := fabricIPK()
	id := newTestIdentity(t, 0xCCCC, 5, ipk)
	verifier := testVerifier{}

	resp := NewResponder(ResponderConfig{Identity: id, Verifier: verifier, SessionID: 0x3001})
	if _, ok := resp.peerParamsForTest(); ok {
		t.Fatal("a responder that saw no Sigma1 reported peer session parameters")
	}

	init := newFixtureInitiator(t, id, verifier, 0x4001)
	sigma1Bytes, err := init.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	sigma1, err := UnmarshalSigma1(sigma1Bytes)
	if err != nil {
		t.Fatal(err)
	}
	sigma1.InitiatorSessionParams = &sessionparams.Parameters{
		SessionIdleInterval:      100000,
		SessionActiveInterval:    70000,
		SessionActiveThreshold:   4000,
		DataModelRevision:        21,
		InteractionModelRevision: 12,
		SpecificationVersion:     0x01040000,
	}
	if _, err := sigma2Of(resp.ProcessSigma1(sigma1.Marshal())); err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}
	got, ok := resp.peerParamsForTest()
	if !ok {
		t.Fatal("initiator supplied session parameters; PeerSessionParameters reported none")
	}
	if got != *sigma1.InitiatorSessionParams {
		t.Fatalf("PeerSessionParameters = %+v, want %+v", got, *sigma1.InitiatorSessionParams)
	}
}
