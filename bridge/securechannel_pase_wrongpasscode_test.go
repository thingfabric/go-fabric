// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// White-box tests of the wrong-passcode PASE failure: a
// Pake3 key-confirmation mismatch (the on-wire symptom of a wrong
// setup passcode) must count toward the PASE brute-force cap, exactly
// as matter.js counts every PASE pairing failure that established no session
// toward the cap of the window (asError, PaseServer.ts:102-103;
// pairingFailed.emit, PaseServer.ts:118-120; Bytes.areEqual,
// PaseServer.ts:185-188 at 2fc8945be). An adapter that swallowed the
// confirmation error into its own StatusReport and returned a nil Go error
// would keep paseFailed's recordFailedAttempt from running — leaving an
// open commissioning window open to unlimited passcode guessing.
//
// Lives in package bridge (not bridge_test) so it can reach the
// unexported PaseAdapter internals, dispatchSecureChannel, and the
// failed-attempt counter directly. Reuses helpers from handlers_test.go
// (newVerifierFactory, buildTestPBKDFParamRequest, paseRoundTrip),
// securechannel_bruteforce_test.go (openedWindow), securechannel_test.go
// (scProto, scHdr), and receive_test.go (newStartedBridge, loopbackSrc).

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

const (
	wrongPasscodeTestPasscode   = uint32(20202021)
	wrongPasscodeTestIterations = 1000
)

func wrongPasscodeTestSalt() []byte { return []byte("SPAKE2P Key Salt") }

// primePaseAdapterToPake1 drives a real PASE handshake up to and
// including Pake1 (PBKDFParamRequest → Pake1) so the adapter's verifier
// sits in the post-Pake1 state, ready to verify a Pake3. The prover's
// pA is a valid curve point (context-independent), so ProcessPake1
// accepts it; the caller supplies its own — genuine or tampered — cA to
// the following ProcessPake3.
func primePaseAdapterToPake1(t *testing.T, a *PaseAdapter) {
	t.Helper()
	salt := wrongPasscodeTestSalt()
	a.setPBKDFParams(wrongPasscodeTestIterations, salt, 1)
	a.rand = fixedRandom{0x11}
	initRand := bytes.Repeat([]byte{0x22}, spake2.PBKDFRandomSize)
	if _, err := a.ProcessPBKDFParamRequest(buildTestPBKDFParamRequest(t, initRand)); err != nil {
		t.Fatalf("ProcessPBKDFParamRequest: %v", err)
	}
	prover, err := spake2.NewProver(wrongPasscodeTestPasscode, salt, wrongPasscodeTestIterations, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewProver: %v", err)
	}
	pA, err := prover.GeneratePake1()
	if err != nil {
		t.Fatalf("GeneratePake1: %v", err)
	}
	if _, err := a.ProcessPake1(spake2.EncodePake1(pA)); err != nil {
		t.Fatalf("ProcessPake1: %v", err)
	}
}

// wrongConfirmationTag is a right-length (ConfirmTagSize) but incorrect
// cA — it decodes cleanly yet fails the verifier's constant-time
// comparison against the expected hAY, exactly as a wrong-passcode
// prover's confirmation would. Mirrors the tampered-cA injection in the
// spake2 confirmation parity test.
func wrongConfirmationTag() []byte { return bytes.Repeat([]byte{0xAB}, spake2.ConfirmTagSize) }

// TestPaseAdapter_Pake3ConfirmationMismatch_SurfacesErrorForBruteForceCount is
// the core case: a wrong-passcode Pake3 confirmation mismatch must
// surface spake2.ErrConfirmationFailed (not be swallowed into a
// self-emitted StatusReport) and must NOT fire the session callback, so
// the SecureChannel router's paseFailed path can emit the single
// StatusReport and count the attempt toward the brute-force cap.
func TestPaseAdapter_Pake3ConfirmationMismatch_SurfacesErrorForBruteForceCount(t *testing.T) {
	t.Parallel()
	a := NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), Verifier: newVerifierFactory(t, nil)})
	primePaseAdapterToPake1(t, a)

	var cbCalled atomic.Bool
	a.setOnEstablished(func(PaseEstablished) error {
		cbCalled.Store(true)
		return nil
	})

	opcode, body, err := replyParts(a.ProcessPake3(spake2.EncodePake3(wrongConfirmationTag())))

	if !errors.Is(err, spake2.ErrConfirmationFailed) {
		t.Fatalf("ProcessPake3 err = %v, want spake2.ErrConfirmationFailed surfaced so handlePase counts the brute-force attempt", err)
	}
	if opcode != 0 || body != nil {
		t.Fatalf("ProcessPake3 returned opcode=0x%02X body_len=%d; want (0, nil) so handlePase — not the adapter — emits the single StatusReport", opcode, len(body))
	}
	if cbCalled.Load() {
		t.Fatal("session-established callback must not fire on a confirmation mismatch")
	}
}

// TestDispatchSecureChannel_WrongPasscodePake3_CountsAndRevokesWindowAtCap
// drives paseMaxErrors full wrong-passcode PASE handshakes through the
// production router (dispatchSecureChannel → runPase → real
// PaseAdapter) and asserts that every mismatch reaches recordFailedAttempt
// and that the cap revokes the open commissioning window: with an adapter
// that swallowed the confirmation error the counter would never move and
// the window would stay open to unlimited guessing.
func TestDispatchSecureChannel_WrongPasscodePake3_CountsAndRevokesWindowAtCap(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		w := openedWindow(t, b)

		a := NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), Verifier: newVerifierFactory(t, nil)})
		a.setPBKDFParams(wrongPasscodeTestIterations, wrongPasscodeTestSalt(), 1)
		a.rand = fixedRandom{0x11}
		b.attachSharedPaseHandler(a)

		// Pre-built, reusable wire payloads for the three handshake steps.
		reqBytes := buildTestPBKDFParamRequest(t, bytes.Repeat([]byte{0x22}, spake2.PBKDFRandomSize))
		prover, err := spake2.NewProver(wrongPasscodeTestPasscode, wrongPasscodeTestSalt(), wrongPasscodeTestIterations, nil, nil, nil)
		if err != nil {
			t.Fatalf("NewProver: %v", err)
		}
		pA, err := prover.GeneratePake1()
		if err != nil {
			t.Fatalf("GeneratePake1: %v", err)
		}
		pake1Payload := spake2.EncodePake1(pA)
		pake3Payload := spake2.EncodePake3(wrongConfirmationTag())

		const exchangeID = uint16(7)
		drive := func() {
			if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(mrp.SCOpcodePBKDFParamRequest, datatype.ExchangeID(exchangeID), false, 0)}, reqBytes); err != nil {
				t.Fatalf("dispatch PBKDFParamRequest: %v", err)
			}
			if err := b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(mrp.SCOpcodePake1, datatype.ExchangeID(exchangeID), false, 0)}, pake1Payload); err != nil {
				t.Fatalf("dispatch Pake1: %v", err)
			}
			// Wrong-passcode Pake3: dispatch returns the confirmation error
			// (paseFailed already emitted the StatusReport + counted it).
			_ = b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(mrp.SCOpcodePake3, datatype.ExchangeID(exchangeID), false, 0)}, pake3Payload)
		}

		for range paseMaxErrors - 1 {
			drive()
		}
		if got := b.gate.attempts(); got != int32(paseMaxErrors-1) {
			t.Fatalf("failedAttempts = %d after %d wrong-passcode attempts, want %d — each wrong-passcode Pake3 must reach recordFailedAttempt", got, paseMaxErrors-1, paseMaxErrors-1)
		}
		if got := w.CurrentWindow(context.Background()).Status; got != admdef.CommissioningWindowStatusEnhancedWindowOpen {
			t.Fatalf("window after %d wrong-passcode attempts = %v, want still Enhanced (open)", paseMaxErrors-1, got)
		}

		// The paseMaxErrors-th genuine failure trips the cap and revokes.
		drive()
		if got := w.CurrentWindow(context.Background()).Status; got != admdef.CommissioningWindowStatusWindowNotOpen {
			t.Fatalf("window after %d wrong-passcode attempts = %v, want Closed (revoked) — the wrong-passcode Pake3 must reach the brute-force cap", paseMaxErrors, got)
		}
	})
}

// TestDispatchSecureChannel_WrongPasscodePake3_StatusReportUsesInvalidParameter
// captures the StatusReport the bridge ships on a wrong-passcode Pake3
// and asserts it carries FAILURE + InvalidParameter. matter.js answers such a
// failure with SecureChannelStatusCode.InvalidParam (PaseServer.ts:215-220 at
// 2fc8945be, cancelPairing → sendError); NoSharedTrustRoots
// is a CASE-only code and must not ride a PASE failure.
func TestDispatchSecureChannel_WrongPasscodePake3_StatusReportUsesInvalidParameter(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		// Not parallel: reads the reply back on a peer socket.
		b, nw := newStartedBridgeNet(t)
		peer := memPeer(t, nw)
		src := peer.UDPAddr()

		a := NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), Verifier: newVerifierFactory(t, nil)})
		primePaseAdapterToPake1(t, a)
		b.attachSharedPaseHandler(a)
		beginPase(t, b, scKey(7))

		// The bridge ships its StatusReport to `src` (our peer socket).
		_ = b.dispatchSecureChannel(inbound{src: routeOf(src), hdr: scHdr(), proto: scProto(mrp.SCOpcodePake3, 7, false, 0)}, spake2.EncodePake3(wrongConfirmationTag()))

		_ = peer.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 1500)
		n, _, err := peer.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("reading StatusReport from bridge: %v", err)
		}
		general, protocol := decodeStatusReportCodes(t, buf[:n])
		if general != mrp.GeneralStatusFailure {
			t.Errorf("StatusReport general code = 0x%04X, want FAILURE 0x%04X", general, mrp.GeneralStatusFailure)
		}
		if protocol != mrp.SecureChannelStatusInvalidParam {
			t.Errorf("StatusReport protocol code = 0x%04X, want InvalidParameter 0x%04X (matter.js sends InvalidParam on PASE failure, not NoSharedTrustRoots 0x%04X)",
				protocol, mrp.SecureChannelStatusInvalidParam, mrp.SecureChannelStatusNoSharedTrustRoots)
		}
	})
}

// TestPaseAdapter_HappyPathPake3_StillEstablishes guards against a
// regression of the success path: a correct Pake3 still fires the
// session-established callback exactly once and closes the handshake
// with StatusReport(SUCCESS, SESSION_ESTABLISHMENT_SUCCESS) — Matter
// §4.14.1.2, PakeFinished.
func TestPaseAdapter_HappyPathPake3_StillEstablishes(t *testing.T) {
	t.Parallel()
	a := NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), Verifier: newVerifierFactory(t, nil)})
	var cbCalls atomic.Int32
	a.setOnEstablished(func(PaseEstablished) error {
		cbCalls.Add(1)
		return nil
	})

	opcode, body, err := paseRoundTrip(t, a)
	if err != nil {
		t.Fatalf("happy-path PASE round trip must still succeed: %v", err)
	}
	if cbCalls.Load() != 1 {
		t.Fatalf("session-established callback fired %d times, want exactly 1", cbCalls.Load())
	}
	if opcode != mrp.SCOpcodeStatusReport {
		t.Fatalf("success opcode = 0x%02X, want StatusReport (0x%02X)", opcode, mrp.SCOpcodeStatusReport)
	}
	if len(body) < 8 {
		t.Fatalf("success StatusReport body = %d bytes, want ≥ 8", len(body))
	}
	general := mrp.GeneralStatusCode(binary.LittleEndian.Uint16(body[0:2]))
	protocol := mrp.SecureChannelStatusCode(binary.LittleEndian.Uint16(body[6:8]))
	if general != mrp.GeneralStatusSuccess {
		t.Errorf("success general code = 0x%04X, want SUCCESS 0x%04X", general, mrp.GeneralStatusSuccess)
	}
	if protocol != mrp.SecureChannelStatusSuccess {
		t.Errorf("success protocol code = 0x%04X, want SESSION_ESTABLISHMENT_SUCCESS 0x%04X", protocol, mrp.SecureChannelStatusSuccess)
	}
}

// TestPaseAdapter_TheCallbackOwnsKe: the shared secret the adapter hands
// its callback is the callback's to overwrite — the adapter does not read
// it again, and a later handshake on the same adapter is not built on the
// overwritten bytes (the node facade overwrites Ke once the session's
// keys are derived).
func TestPaseAdapter_TheCallbackOwnsKe(t *testing.T) {
	t.Parallel()
	a := NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), Verifier: newVerifierFactory(t, nil)})
	var seen [][]byte
	a.setOnEstablished(func(est PaseEstablished) error {
		ke := est.SharedSecret
		if len(ke) != 16 || bytes.Equal(ke, make([]byte, 16)) {
			t.Errorf("the callback was handed Ke = %x, want 16 bytes that are not all zero", ke)
		}
		seen = append(seen, bytes.Clone(ke))
		clear(ke)
		return nil
	})
	for round := range 2 {
		opcode, _, err := paseRoundTrip(t, a)
		if err != nil || opcode != mrp.SCOpcodeStatusReport {
			t.Fatalf("round %d after the callback overwrote Ke: opcode 0x%02X, %v", round, opcode, err)
		}
	}
	if len(seen) != 2 {
		t.Fatalf("the callback ran %d times, want 2", len(seen))
	}
}

// decodeStatusReportCodes strips the message + protocol headers off a
// captured Secure-Channel datagram and returns the StatusReport general
// + protocol codes (little-endian uint16s at body offsets 0 and 6 per
// Matter §4.11.1.2).
func decodeStatusReportCodes(t *testing.T, datagram []byte) (general mrp.GeneralStatusCode, protocol mrp.SecureChannelStatusCode) {
	t.Helper()
	_, n1, err := message.UnmarshalHeader(datagram)
	if err != nil {
		t.Fatalf("UnmarshalHeader: %v", err)
	}
	_, n2, err := message.UnmarshalProtocolHeader(datagram[n1:])
	if err != nil {
		t.Fatalf("UnmarshalProtocolHeader: %v", err)
	}
	r, ok := mrp.DecodeStatusReport(datagram[n1+n2:])
	if !ok {
		t.Fatalf("StatusReport body too short: %d bytes", len(datagram[n1+n2:]))
	}
	return r.General, mrp.SecureChannelStatusCode(r.Protocol)
}
