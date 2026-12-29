// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// White-box tests for two CaseAdapter contracts: the Secure-Channel
// status code a Sigma1 addressing an unknown fabric earns, and the
// `established` gate that decides when the session-established callback
// fires. Lives in package bridge to reach the adapter and the
// Secure-Channel router directly.

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// statusReportCodes splits a Secure-Channel StatusReport body into its
// general and protocol codes ([mrp.StatusReport] layout).
func statusReportCodes(t *testing.T, body []byte) (general mrp.GeneralStatusCode, protocol mrp.SecureChannelStatusCode) {
	t.Helper()
	r, ok := mrp.DecodeStatusReport(body)
	if !ok {
		t.Fatalf("StatusReport body too short: %d bytes", len(body))
	}
	return r.General, mrp.SecureChannelStatusCode(r.Protocol)
}

// missingFabricResolver reports every Sigma1 destination as unknown.
type missingFabricResolver struct{}

func (missingFabricResolver) ResolveSigma1Destination([32]byte, [sigma.RandomSize]byte) (*sigma.Identity, sigma.PeerVerifier, bool) {
	return nil, nil, false
}

func (missingFabricResolver) ResolveFabricIndex(datatype.FabricIndex) (*sigma.Identity, sigma.PeerVerifier, bool) {
	return nil, nil, false
}

func (missingFabricResolver) CommitResolution() {}

// TestCaseAdapter_UnknownFabricSigma1_AnswersNoSharedTrustRoots pins the
// status code for a Sigma1 whose DestinationID addresses no fabric this
// node holds: StatusReport(NoSharedTrustRoots), and no Sigma2. matter.js
// CaseServer.ts:90-91 (at 2fc8945be) sends NoSharedTrustRoots for
// FabricNotFoundError and InvalidParam for the rest it answers (:94-95).
func TestCaseAdapter_UnknownFabricSigma1_AnswersNoSharedTrustRoots(t *testing.T) {
	t.Parallel()
	a := NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{
		SessionParameters: ownParameters(),
		Verifier:          caseTestVerifier{}, SessionID: 0x2001, Resolver: missingFabricResolver{},
	}})
	initiator := newFixtureInitiator(t, newCaseTestIdentity(t, 0xAAAA, 1, newCaseTestIPK(t)), caseTestVerifier{}, 0x1001)
	fired := false
	a.setOnEstablished(func(sigma.Established) error { fired = true; return nil })

	sigma1Bytes, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	op, payload, err := replyParts(a.ProcessSigma1(sigma1Bytes))
	if err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}
	if op != mrp.SCOpcodeStatusReport {
		t.Fatalf("opcode = %#x, want StatusReport %#x (a Sigma2 must not be produced for an unknown fabric)", op, mrp.SCOpcodeStatusReport)
	}
	general, protocol := statusReportCodes(t, payload)
	if general != mrp.GeneralStatusFailure {
		t.Errorf("general code = %#x, want FAILURE %#x", general, mrp.GeneralStatusFailure)
	}
	if protocol != mrp.SecureChannelStatusNoSharedTrustRoots {
		t.Errorf("protocol code = %#x, want NoSharedTrustRoots %#x", protocol, mrp.SecureChannelStatusNoSharedTrustRoots)
	}
	if fired {
		t.Error("onEstablished fired for a rejected Sigma1")
	}
}

// erroringCaseHandler returns a fixed error from ProcessSigma1.
type erroringCaseHandler struct{ err error }

func (h erroringCaseHandler) ProcessSigma1([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{}, h.err
}

func (h erroringCaseHandler) ProcessSigma3([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{}, h.err
}

// TestHandleCase_ErrorMapsToSecureChannelStatusCode pins the router's
// mapping for a CaseHandler that surfaces an error: ErrNoSharedTrustRoots
// → NoSharedTrustRoots, any other failure → InvalidParameter (matter.js
// CaseServer.ts:90-96 at 2fc8945be).
func TestHandleCase_ErrorMapsToSecureChannelStatusCode(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want mrp.SecureChannelStatusCode
	}{
		{"no shared trust roots", sigma.ErrNoSharedTrustRoots, mrp.SecureChannelStatusNoSharedTrustRoots},
		{"other failure", errors.New("sigma: signature verify failed"), mrp.SecureChannelStatusInvalidParam},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				b, nw := newStartedBridgeNet(t)
				peer := memPeer(t, nw)
				src := peer.UDPAddr()
				b.attachSharedCaseHandler(erroringCaseHandler{err: tc.err})

				_ = b.dispatchSecureChannel(inbound{src: routeOf(src), hdr: scHdr(), proto: scProto(mrp.SCOpcodeSigma1, 9, false, 0)}, []byte{0x15, 0x18})

				_ = peer.SetReadDeadline(time.Now().Add(2 * time.Second))
				buf := make([]byte, 1500)
				n, _, err := peer.ReadFromUDP(buf)
				if err != nil {
					t.Fatalf("reading StatusReport from bridge: %v", err)
				}
				general, protocol := decodeStatusReportCodes(t, buf[:n])
				if general != mrp.GeneralStatusFailure {
					t.Errorf("general code = %#x, want FAILURE", general)
				}
				if protocol != tc.want {
					t.Errorf("protocol code = %#x, want %#x", protocol, tc.want)
				}
			})
		})
	}
}

// TestCaseAdapter_Sigma1ReplayDoesNotReopenTheEstablishedGate pins that
// a Sigma1 replay never lets a Sigma3 retransmit fire onEstablished a
// second time, which would re-register the session and displace the live
// one: while the handshake is in progress the responder answers the same
// Sigma1 with its cached Sigma2 (secure/sigma/protocol.go
// processSigma1Locked); once it finished, the same Sigma1 begins afresh
// with a fresh Sigma2, and the finished handshake's Sigma3 fails against
// it.
func TestCaseAdapter_Sigma1ReplayDoesNotReopenTheEstablishedGate(t *testing.T) {
	t.Parallel()
	a, initiator, responder := pairedCaseAdapter(t)
	calls := 0
	a.setOnEstablished(func(sigma.Established) error { calls++; return nil })

	sigma1Bytes, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatalf("GenerateSigma1: %v", err)
	}
	op1, sigma2First, err := replyParts(a.ProcessSigma1(sigma1Bytes))
	if err != nil || op1 != mrp.SCOpcodeSigma2 {
		t.Fatalf("ProcessSigma1: op=%#x err=%v", op1, err)
	}
	sigma2Struct, err := sigma2Of(responder.ProcessSigma1(sigma1Bytes)) // replay: cached Sigma2
	if err != nil {
		t.Fatalf("responder.ProcessSigma1 replay: %v", err)
	}
	if !bytes.Equal(sigma2Struct.Marshal(), sigma2First) {
		t.Fatal("the Sigma1 replay while the handshake is in progress produced a different Sigma2, want the cached one")
	}
	sigma3Bytes, err := initiator.ProcessSigma2Bytes(sigma2Struct.Marshal())
	if err != nil {
		t.Fatalf("initiator.ProcessSigma2: %v", err)
	}
	if _, err := a.ProcessSigma3(sigma3Bytes); err != nil {
		t.Fatalf("ProcessSigma3: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls after the handshake = %d, want 1", calls)
	}
	// The establishing Sigma3 again is not answered.
	if op, reply, err := replyParts(a.ProcessSigma3(sigma3Bytes)); err != nil || op != 0 || reply != nil {
		t.Fatalf("the establishing Sigma3 again: op=%#x reply=%x err=%v, want no answer", op, reply, err)
	}
	if calls != 1 {
		t.Fatalf("calls after the establishing Sigma3 again = %d, want 1", calls)
	}

	// MRP retransmit of Sigma1 (our Sigma2 ack was in flight), then of Sigma3.
	op2, sigma2Again, err := replyParts(a.ProcessSigma1(sigma1Bytes))
	if err != nil || op2 != mrp.SCOpcodeSigma2 {
		t.Fatalf("ProcessSigma1 replay: op=%#x err=%v", op2, err)
	}
	if bytes.Equal(sigma2First, sigma2Again) {
		t.Fatal("the Sigma1 replay after the handshake finished produced the finished handshake's Sigma2, want a fresh one")
	}
	op3, report, err := replyParts(a.ProcessSigma3(sigma3Bytes))
	if err != nil {
		t.Fatalf("ProcessSigma3 retransmit: %v", err)
	}
	if r, ok := mrp.DecodeStatusReport(report); op3 != mrp.SCOpcodeStatusReport || !ok || r.General != mrp.GeneralStatusFailure {
		t.Errorf("the finished handshake's Sigma3 after the fresh Sigma2 answered opcode %#x general %d, want a failure StatusReport", op3, r.General)
	}
	if calls != 1 {
		t.Errorf("onEstablished calls = %d after a Sigma1 + Sigma3 retransmit, want 1 (the finished handshake's Sigma3 completes no fresh one)", calls)
	}
}

// TestCaseAdapter_SecondResumeWithFreshSessionIDFiresOnEstablished pins
// that every successful resume whose responder session id differs from
// the last established one installs its keys: with a session-id renewer
// wired the second resume on a live adapter announces a fresh id, and
// the peer would otherwise be handed a slot whose keys are the old ones.
func TestCaseAdapter_SecondResumeWithFreshSessionIDFiresOnEstablished(t *testing.T) {
	t.Parallel()
	ipk := newCaseTestIPK(t)
	respID := newCaseTestIdentity(t, 0xBBBB, 1, ipk)

	sigma1Bytes, secret, rid := buildResumeSigma1(t)
	responder := sigma.ResponderConfig{
		SessionParameters: ownParameters(),
		Identity:          respID, Verifier: caseTestVerifier{}, SessionID: 0x2001,
		RenewSessionID: func(previous datatype.SessionID) (datatype.SessionID, bool) { return previous + 1, true },
		Resumption:     &fakeResumptionStore{id: rid, secret: secret},
	}

	a := NewCaseAdapter(CaseConfig{Responder: responder})
	var seenIDs []uint16
	a.setOnEstablished(func(sigma.Established) error {
		seenIDs = append(seenIDs, uint16(a.staked))
		return nil
	})

	for round := 1; round <= 2; round++ {
		op, _, err := replyParts(a.ProcessSigma1(sigma1Bytes))
		if err != nil {
			t.Fatalf("ProcessSigma1 resume #%d: %v", round, err)
		}
		if op != mrp.SCOpcodeSigma2Resume {
			t.Fatalf("resume #%d: opcode=%#x, want Sigma2Resume", round, op)
		}
	}
	if len(seenIDs) != 2 {
		t.Fatalf("onEstablished fired %d time(s) for two resumes with fresh session ids, want 2 (ids seen: %v)", len(seenIDs), seenIDs)
	}
	if seenIDs[0] == seenIDs[1] {
		t.Errorf("both resumes established under session id %#x; the second must carry the renewed id", seenIDs[0])
	}
}

// TestCaseAdapter_SecondResumeWithSameSessionIDDoesNotRefire is the
// negative control for the gate: without a renewer the second resume
// re-announces the id already established, and the callback stays quiet
// so the live session is not re-registered.
func TestCaseAdapter_SecondResumeWithSameSessionIDDoesNotRefire(t *testing.T) {
	t.Parallel()
	ipk := newCaseTestIPK(t)
	respID := newCaseTestIdentity(t, 0xBBBB, 1, ipk)

	sigma1Bytes, secret, rid := buildResumeSigma1(t)
	responder := sigma.ResponderConfig{
		SessionParameters: ownParameters(),
		Identity:          respID, Verifier: caseTestVerifier{}, SessionID: 0x2001,
		Resumption: &fakeResumptionStore{id: rid, secret: secret},
	}

	a := NewCaseAdapter(CaseConfig{Responder: responder})
	calls := 0
	a.setOnEstablished(func(sigma.Established) error { calls++; return nil })
	for round := 1; round <= 2; round++ {
		if _, err := a.ProcessSigma1(sigma1Bytes); err != nil {
			t.Fatalf("ProcessSigma1 resume #%d: %v", round, err)
		}
	}
	if calls != 1 {
		t.Errorf("onEstablished fired %d time(s) for two resumes on the same session id, want 1", calls)
	}
}
