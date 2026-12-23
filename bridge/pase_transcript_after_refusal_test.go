// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"errors"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestPaseRefusalEndsTheTranscript: a refused PASE step ends the
// handshake — the router sends the failure report, counts it and frees
// the single-active-PASE claim — so the PBKDFParamRequest/Response
// transcript the adapter captured for it goes with it. A Pake1 that
// follows on the same exchange, without a new PBKDFParamRequest, reaches
// no verifier and is answered with no Pake2: the router drops that Pake1,
// as the handshake no longer holds the claim (resolvePaseContinuation;
// R2-P5 Fable F3). A further PBKDFParamRequest of the
// handshake ends the pairing at the router, counted, before it reaches the
// adapter (TestRepeatedPBKDFParamRequestEndsThePairing, review II
// R2-P6-sec-0304).
func TestPaseRefusalEndsTheTranscript(t *testing.T) {
	t.Parallel()
	prover, err := spake2.NewProver(20202021, failureCountTestSalt(), failureCountTestIterations, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewProver: %v", err)
	}
	pA, err := prover.GeneratePake1()
	if err != nil {
		t.Fatalf("GeneratePake1: %v", err)
	}
	goodPake1 := spake2.EncodePake1(pA)
	badPake1 := spake2.EncodePake1(make([]byte, 10)) // wrong pA length
	badPake3 := spake2.EncodePake3(make([]byte, 10)) // wrong cA length
	request := buildTestPBKDFParamRequest(t, bytes.Repeat([]byte{0x22}, spake2.PBKDFRandomSize))
	refusedRequest := buildTestPBKDFParamRequestPasscodeID(t, bytes.Repeat([]byte{0x22}, spake2.PBKDFRandomSize), 1)

	type step struct {
		opcode  mrp.SCOpcode
		payload []byte
	}
	for _, tc := range []struct {
		name     string
		refusal  []step // after a well-formed PBKDFParamRequest
		wantPake int32  // verifiers built over the whole run
	}{
		{"a refused Pake1", []step{{mrp.SCOpcodePake1, badPake1}}, 1},
		{"a refused Pake3", []step{{mrp.SCOpcodePake1, goodPake1}, {mrp.SCOpcodePake3, badPake3}}, 1},
		{"a refused PBKDFParamRequest", []step{{mrp.SCOpcodePBKDFParamRequest, refusedRequest}}, 0},
		{"a Pake3 without a Pake1", []step{{mrp.SCOpcodePake3, badPake3}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b := newStartedBridge(t)
				var built atomic.Int32
				a := NewPaseAdapter(PaseConfig{Verifier: newVerifierFactory(t, &built)})
				a.setPBKDFParams(failureCountTestIterations, failureCountTestSalt(), 1)
				a.rand = fixedRandom{0x11}
				b.AttachPaseHandlerProvider(func(HandshakeKey) PaseHandler { return a })
				const exchangeID = uint16(7)
				if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(mrp.SCOpcodePBKDFParamRequest, datatype.ExchangeID(exchangeID), false, 0)}, request); err != nil {
					t.Fatalf("PBKDFParamRequest: %v", err)
				}
				for _, s := range tc.refusal {
					_ = b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(s.opcode, datatype.ExchangeID(exchangeID), false, 0)}, s.payload)
				}
				if got := b.gate.attempts(); got != 1 {
					t.Fatalf("failedAttempts = %d after the refusal, want 1", got)
				}
				_ = b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(mrp.SCOpcodePake1, datatype.ExchangeID(exchangeID), false, 0)}, goodPake1)
				if got := built.Load(); got != tc.wantPake {
					t.Fatalf("verifiers built = %d, want %d: the Pake1 after the refusal was computed against the ended handshake's transcript", got, tc.wantPake)
				}
			})
		})
	}
}

// TestPaseConfirmedPake3EndsTheTranscript: a confirmed Pake3 ends the
// handshake as a refusal does — the PBKDFParamRequest/Response transcript
// it captured is dropped with the verifier, so a later Pake1 on the
// adapter has no context to run against (R2-P5 Fable F6).
func TestPaseConfirmedPake3EndsTheTranscript(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterWithVerifier(t)
	if _, _, err := paseRoundTrip(t, a); err != nil {
		t.Fatalf("PASE round-trip: %v", err)
	}
	a.mu.Lock()
	req, resp, v := len(a.request), len(a.response), a.verifier
	a.mu.Unlock()
	if req != 0 || resp != 0 || v != nil {
		t.Fatalf("after a confirmed Pake3: transcript %d+%d bytes, verifier %v; want none", req, resp, v != nil)
	}
	if _, err := a.ProcessPake1(testPake1(t)); !errors.Is(err, errPaseStepOutOfOrder) {
		t.Fatalf("a Pake1 after the pairing: %v, want errPaseStepOutOfOrder", err)
	}
}
