// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/secure/spake2"
	mstore "thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// newTestVerifier builds a real spake2.Verifier so the nil-guard is not
// tripped and the malformed-payload path is exercised instead.
func newTestVerifier(t *testing.T) *spake2.Verifier {
	t.Helper()
	salt := []byte("SPAKE2P Key Salt") // exactly 16 bytes
	vc, err := spake2.NewVerifierContext(20202021, salt, 1000)
	if err != nil {
		t.Fatalf("NewVerifierContext: %v", err)
	}
	return spake2.NewVerifier(vc, nil, nil, []byte(spake2.MatterContext))
}

// TestPaseAdapter_PBKDFParamsMissing — ProcessPBKDFParamRequest
// returns ErrPBKDFParamsMissing on an adapter without PBKDF parameters.
func TestPaseAdapter_PBKDFParamsMissing(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterOn(nil) // verifier not consulted on the missing-config path
	_, err := a.ProcessPBKDFParamRequest([]byte{})
	if !errors.Is(err, ErrPBKDFParamsMissing) {
		t.Fatalf("err = %v, want ErrPBKDFParamsMissing", err)
	}
}

// TestPaseAdapter_NilVerifierProcessPake1Errors — nil verifier → non-nil
// error from ProcessPake1.
func TestPaseAdapter_NilVerifierProcessPake1Errors(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterOn(nil)
	_, err := a.ProcessPake1([]byte{0x01, 0x02})
	if err == nil {
		t.Fatal("expected non-nil error from ProcessPake1 with nil verifier")
	}
}

// TestPaseAdapter_NilVerifierProcessPake3Errors — nil verifier → non-nil
// error from ProcessPake3.
func TestPaseAdapter_NilVerifierProcessPake3Errors(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterOn(nil)
	_, err := a.ProcessPake3([]byte{0x01, 0x02})
	if err == nil {
		t.Fatal("expected non-nil error from ProcessPake3 with nil verifier")
	}
}

// TestPaseAdapter_MalformedPake1Errors — non-nil verifier + malformed
// payload → the decode error is RETURNED (not swallowed into a
// self-emitted StatusReport) so the SecureChannel router counts the
// attempt toward the PASE brute-force cap. matter.js counts every PASE
// pairing failure — a malformed Pake1 included — toward
// PASE_COMMISSIONING_MAX_ERRORS, see PaseServer.ts:172 → :94-95.
func TestPaseAdapter_MalformedPake1Errors(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterOn(newTestVerifier(t))
	a.stage = paseAwaitPake1
	opcode, body, err := replyParts(a.ProcessPake1([]byte{0xFF}))
	if err == nil {
		t.Fatal("malformed Pake1 must return an error so handlePase counts the brute-force attempt")
	}
	if opcode != 0 || body != nil {
		t.Fatalf("malformed Pake1 returned opcode=0x%02X body_len=%d; want (0, nil) so handlePase emits the single StatusReport", opcode, len(body))
	}
}

// TestPaseAdapter_MalformedPake3Errors — non-nil verifier + malformed
// payload → the decode error is RETURNED (not swallowed into a
// self-emitted StatusReport) so the SecureChannel router counts the
// attempt toward the PASE brute-force cap. matter.js counts every PASE
// pairing failure toward PASE_COMMISSIONING_MAX_ERRORS — see
// PaseServer.ts:94-95.
func TestPaseAdapter_MalformedPake3Errors(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterOn(newTestVerifier(t))
	a.verifier, a.stage = newTestVerifier(t), paseAwaitPake3
	opcode, body, err := replyParts(a.ProcessPake3([]byte{0xFF}))
	if err == nil {
		t.Fatal("malformed Pake3 must return an error so handlePase counts the brute-force attempt")
	}
	if opcode != 0 || body != nil {
		t.Fatalf("malformed Pake3 returned opcode=0x%02X body_len=%d; want (0, nil) so handlePase emits the single StatusReport", opcode, len(body))
	}
}

// TestCaseAdapter_Sigma2ResumeNotImplemented — ProcessSigma2Resume
// always returns a non-nil error regardless of payload.
func TestCaseAdapter_Sigma2ResumeNotImplemented(t *testing.T) {
	t.Parallel()
	a := NewCaseAdapter(CaseConfig{})
	_, err := a.ProcessSigma2Resume([]byte{})
	if err == nil {
		t.Fatal("expected non-nil error from ProcessSigma2Resume")
	}
}

// --- PaseAdapter callback tests ---

// paseRoundTrip is a test helper that runs a full PASE exchange
// (PBKDFParam → Pake1 → Pake2 → Pake3) using a real Prover and the
// given PaseAdapter, returning the error from ProcessPake3. Both
// sides use passcode 20202021 + the canonical salt and bind their
// SPAKE2+ context to the negotiated PBKDFParam wire bytes per
// Matter §4.14.1.2.
func paseRoundTrip(t *testing.T, a *PaseAdapter) (opcode mrp.SCOpcode, body []byte, err error) {
	t.Helper()
	pake3 := paseHandshakeToPake3(t, a)
	return replyParts(a.ProcessPake3(pake3))
}

// paseHandshakeToPake3 drives PBKDFParam → Pake1 → Pake2 against the
// adapter and returns the encoded Pake3 the commissioner would send
// next. Split out of [paseRoundTrip] so tests that must invoke
// ProcessPake3 from their own goroutine (deadlock detection) keep all
// t.Fatalf calls on the test goroutine.
func paseHandshakeToPake3(t *testing.T, a *PaseAdapter) []byte {
	t.Helper()
	const (
		passcode   = uint32(20202021)
		iterations = 1000
	)
	salt := []byte("SPAKE2P Key Salt")

	// 1. Prime the adapter with PBKDF params so ProcessPBKDFParamRequest
	//    can build a response. Wire up a deterministic random source
	//    so the captured response bytes are stable across reruns.
	a.setPBKDFParams(uint32(iterations), salt, 1)
	a.cfg.random = func() [spake2.PBKDFRandomSize]byte {
		return [spake2.PBKDFRandomSize]byte{0x11}
	}

	// 2. Build a synthetic PBKDFParamRequest and run it through the
	//    adapter. Use a fixed initiator-random so the test stays
	//    deterministic.
	initRand := make([]byte, spake2.PBKDFRandomSize)
	for i := range initRand {
		initRand[i] = 0x22
	}
	reqBytes := buildTestPBKDFParamRequest(t, initRand)
	_, respBytes, err := replyParts(a.ProcessPBKDFParamRequest(reqBytes))
	if err != nil {
		t.Fatalf("PaseAdapter.ProcessPBKDFParamRequest: %v", err)
	}

	// 3. Build the SPAKE2+ context from the captured wire bytes —
	//    this MUST match what the adapter computed internally.
	h := sha256.New()
	h.Write([]byte(spake2.MatterContext))
	h.Write(reqBytes)
	h.Write(respBytes)
	paseCtx := h.Sum(nil)

	prover, err := spake2.NewProver(passcode, salt, iterations, nil, nil, paseCtx)
	if err != nil {
		t.Fatalf("NewProver: %v", err)
	}
	pA, err := prover.GeneratePake1()
	if err != nil {
		t.Fatalf("GeneratePake1: %v", err)
	}

	_, pake2Bytes, err := replyParts(a.ProcessPake1(spake2.EncodePake1(pA)))
	if err != nil {
		t.Fatalf("PaseAdapter.ProcessPake1: %v", err)
	}

	pB, cB, err := spake2.DecodePake2(pake2Bytes)
	if err != nil {
		t.Fatalf("DecodePake2: %v", err)
	}
	cA, err := prover.ProcessPake2(pB, cB)
	if err != nil {
		t.Fatalf("prover.ProcessPake2: %v", err)
	}

	return spake2.EncodePake3(cA)
}

// buildTestPBKDFParamRequest assembles a minimal PBKDFParamRequest
// TLV payload (32B initiatorRandom, sessionID=42, passcodeID=0,
// HasPBKDFParameters=false) for the round-trip helper. Inline
// hand-rolled TLV bytes — keeps the helper free of additional
// imports.
func buildTestPBKDFParamRequest(t *testing.T, initRand []byte) []byte {
	t.Helper()
	if len(initRand) != spake2.PBKDFRandomSize {
		t.Fatalf("buildTestPBKDFParamRequest: initRand must be %d bytes", spake2.PBKDFRandomSize)
	}
	// TLV: anonymous Structure { [1]: octets(32), [2]: u16(42), [3]: u16(0), [4]: bool(false) }
	out := make([]byte, 0, 4+len(initRand)+11)
	out = append(
		out,
		0x15,                                     // anonymous Structure
		0x30, 0x01, byte(spake2.PBKDFRandomSize), // ContextTag1, octet-string-1byte-len, len=32
	)
	out = append(out, initRand...)
	out = append(
		out,
		0x25, 0x02, 0x2A, 0x00, // ContextTag2, uint16, 42
		0x25, 0x03, 0x00, 0x00, // ContextTag3, uint16, 0
		0x28, 0x04, // ContextTag4, bool false
		0x18, // EndContainer
	)
	return out
}

// newPaseAdapterWithVerifier builds a PaseAdapter wrapping a verifier
// factory for passcode 20202021 and the canonical salt. Uses the
// factory variant so each Pake1 receives the per-exchange SPAKE2+
// context derived from the real PBKDFParam round in paseRoundTrip.
func newPaseAdapterWithVerifier(t *testing.T) *PaseAdapter {
	t.Helper()
	return NewPaseAdapter(PaseConfig{Verifier: newVerifierFactory(t, nil)})
}

// TestPaseAdapter_CallbackInvokedOnSuccess — runs a full PASE round and
// asserts the callback fires exactly once with a 16-byte sharedSecret.
func TestPaseAdapter_CallbackInvokedOnSuccess(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterWithVerifier(t)

	var cbCalls atomic.Int32
	var cbSecret []byte
	var cbMu sync.Mutex
	a.setOnEstablished(func(est PaseEstablished) error {
		cbCalls.Add(1)
		cbMu.Lock()
		cbSecret = append([]byte(nil), est.SharedSecret...)
		cbMu.Unlock()
		return nil
	})

	if _, _, err := paseRoundTrip(t, a); err != nil {
		t.Fatalf("PASE round-trip: %v", err)
	}
	if cbCalls.Load() != 1 {
		t.Fatalf("callback invoked %d times, want 1", cbCalls.Load())
	}
	cbMu.Lock()
	secretLen := len(cbSecret)
	cbMu.Unlock()
	if secretLen != spake2.SharedSecretSize {
		t.Fatalf("callback sharedSecret length = %d, want %d", secretLen, spake2.SharedSecretSize)
	}
}

// TestPaseAdapter_OnEstablishedRunsOutsideAdapterLock — the daemon's
// production pickup callback reads adapter state (PeerSessionParams)
// while handling OnSessionEstablished, so the callback MUST run
// outside the adapter mutex. Invoked under a.mu it self-deadlocks
// the PASE receive goroutine: the commissioner never receives the
// closing SESSION_ESTABLISHMENT_SUCCESS StatusReport and times out
// after Pake3 with only a standalone ack on the wire. Mirrors
// matter.js packages/protocol/src/session/pase/PaseServer.ts:151-157
// — the pickup reads the initiator's session params post-verify with
// no adapter lock held.
func TestPaseAdapter_OnEstablishedRunsOutsideAdapterLock(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterWithVerifier(t)

	var gotParams atomic.Bool
	a.setOnEstablished(func(PaseEstablished) error {
		// Calling back into the adapter is what the daemon's
		// production callback does; it must not deadlock. Under the
		// adapter mutex TryLock fails — a deterministic signal, where
		// the call itself would deadlock.
		if !a.mu.TryLock() {
			t.Error("ProcessPake3 deadlocks: OnSessionEstablished ran under the adapter mutex")
			return nil
		}
		a.mu.Unlock()
		_ = a.PeerSessionParams()
		gotParams.Store(true)
		return nil
	})

	pake3 := paseHandshakeToPake3(t, a)

	op, body, err := replyParts(a.ProcessPake3(pake3))
	if err != nil {
		t.Fatalf("ProcessPake3: %v", err)
	}
	if op != mrp.SCOpcodeStatusReport || len(body) == 0 {
		t.Fatalf("ProcessPake3 returned opcode=0x%X body=%d bytes, want StatusReport", op, len(body))
	}
	if !gotParams.Load() {
		t.Fatal("callback did not run")
	}
}

// TestPaseAdapter_CallbackErrorWrapped — callback returning an error
// causes ProcessPake3 to return an error containing both the
// "PASE session pickup" prefix and the original message.
func TestPaseAdapter_CallbackErrorWrapped(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterWithVerifier(t)
	a.setOnEstablished(func(PaseEstablished) error {
		return errors.New("rejected")
	})

	_, _, err := paseRoundTrip(t, a)
	if err == nil {
		t.Fatal("expected non-nil error when callback returns error")
	}
	if !strings.Contains(err.Error(), "PASE session pickup") {
		t.Errorf("error %q does not contain %q", err.Error(), "PASE session pickup")
	}
	if !strings.Contains(err.Error(), "rejected") {
		t.Errorf("error %q does not contain %q", err.Error(), "rejected")
	}
}

// TestPaseAdapter_NoCallbackOnDecodeError — a malformed Pake3 payload
// must RETURN the decode error (so handlePase counts the brute-force
// attempt) and must NOT invoke the session callback.
func TestPaseAdapter_NoCallbackOnDecodeError(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterOn(newTestVerifier(t))
	var called atomic.Bool
	a.setOnEstablished(func(PaseEstablished) error {
		called.Store(true)
		return nil
	})
	opcode, body, err := replyParts(a.ProcessPake3([]byte{0xFF})) // malformed
	if err == nil {
		t.Fatal("malformed Pake3 must return an error so handlePase counts the brute-force attempt")
	}
	if opcode != 0 || body != nil {
		t.Fatalf("malformed Pake3 returned opcode=0x%02X body_len=%d; want (0, nil)", opcode, len(body))
	}
	if called.Load() {
		t.Fatal("callback must not be invoked when Pake3 decode fails")
	}
}

// --- CaseAdapter callback tests ---

// TestCaseAdapter_NoCallbackOnError: a Sigma3 no Sigma1 went before is
// refused and hands the host no session.
func TestCaseAdapter_NoCallbackOnError(t *testing.T) {
	t.Parallel()
	var called atomic.Bool
	a := NewCaseAdapter(CaseConfig{OnEstablished: func(sigma.Established) error {
		called.Store(true)
		return nil
	}})
	res, err := a.step(caseAwaitSigma3, []byte{0xFF})
	if err != nil || res.outcome != stepRefused || !failureReport(res.reply) {
		t.Fatalf("Sigma3: %+v, err %v; want a failure report", res, err)
	}
	if called.Load() {
		t.Fatal("the host was handed a session")
	}
}

// --- OperationalSessionLookup tests ---

// bridgeNoopResumptionStore satisfies operational.ResumptionStore with
// no-op methods for bridge-package tests that never exercise resumption.
type bridgeNoopResumptionStore struct{}

func (bridgeNoopResumptionStore) UpsertResumption(_ context.Context, _ mstore.ResumptionRecord) error {
	return nil
}

func (bridgeNoopResumptionStore) GetResumptionByID(_ context.Context, _ []byte) (mstore.ResumptionRecord, error) {
	return mstore.ResumptionRecord{}, mstore.ErrResumptionNotFound
}

func (bridgeNoopResumptionStore) GetResumptionByPeer(_ context.Context, _ datatype.FabricIndex, _ datatype.NodeID) (mstore.ResumptionRecord, error) {
	return mstore.ResumptionRecord{}, mstore.ErrResumptionNotFound
}

func (bridgeNoopResumptionStore) RemoveResumption(_ context.Context, _ datatype.FabricIndex, _ datatype.NodeID) error {
	return nil
}

// TestOperationalSessionLookup_NilReturnsFalse — nil receiver and nil
// get function both return (nil, false) without panicking.
func TestOperationalSessionLookup_NilReturnsFalse(t *testing.T) {
	t.Parallel()
	// Nil receiver.
	var nilLookup *OperationalSessionLookup
	sess, ok := nilLookup.Lookup(42)
	if ok || sess != nil {
		t.Fatal("nil receiver: expected (nil, false)")
	}
	// The zero adapter, not built by the constructor.
	sess, ok = (&OperationalSessionLookup{}).Lookup(42)
	if ok || sess != nil {
		t.Fatal("zero adapter: expected (nil, false)")
	}
}

// TestOperationalSessionLookup_DelegatesToFn — wraps a stub get
// function and verifies the adapter routes calls correctly.
func TestOperationalSessionLookup_DelegatesToFn(t *testing.T) {
	t.Parallel()
	// Build a real Session so the pointer comparison is meaningful.
	want, err := channel.New(channel.Config{
		EncryptKey:  make([]byte, 16),
		DecryptKey:  make([]byte, 16),
		LocalNodeID: 1,
		PeerNodeID:  2,
	})
	if err != nil {
		t.Fatalf("channel.New: %v", err)
	}
	get := func(id datatype.SessionID) (*channel.Session, bool) {
		if id == 42 {
			return want, true
		}
		return nil, false
	}
	l := mustSessionLookup(t, get, noDescriptor, SessionResolvers{})
	got, ok := l.Lookup(42)
	if !ok || got != want {
		t.Fatalf("Lookup(42) = (%v, %v), want (%v, true)", got, ok, want)
	}
	got, ok = l.Lookup(43)
	if ok || got != nil {
		t.Fatalf("Lookup(43) = (%v, %v), want (nil, false)", got, ok)
	}
}

// buildBridgeRequestPayload constructs a raw TLV PBKDFParamRequest for
// bridge handler tests. The tlv package is not imported here so we
// encode the bytes manually using the Matter §A.7 control-byte
// formulas (TagKindContext=1, so control = 1<<5 | ElementType).
func buildBridgeRequestPayload(rand32 []byte, sessionID datatype.SessionID, hasPBKDF bool) []byte {
	const (
		controlAnonStruct   = byte(0x15) // AnonymousTag + TypeStructure
		controlEndContainer = byte(0x18)
	)
	// context-tag octet-string-1: control = 0b001_00000 | 0b00010000 = 0x30; tag byte; length byte; data
	writeOctets1 := func(tag uint8, data []byte) []byte {
		out := make([]byte, 0, 3+len(data))
		out = append(out, 0x30, tag, byte(len(data))) //nolint:gosec // G115: test data slices are short (< 256 bytes) by construction
		return append(out, data...)
	}
	// context-tag uint8: control = 0b001_00000 | 0b00000100 = 0x24; tag; value
	writeUint8 := func(tag, val uint8) []byte {
		return []byte{0x24, tag, val}
	}
	// context-tag uint16: control = 0b001_00000 | 0b00000101 = 0x25; tag; lo; hi
	writeUint16 := func(tag uint8, val uint16) []byte {
		return []byte{0x25, tag, byte(val), byte(val >> 8)} //nolint:gosec // G115: little-endian uint16 byte extraction; each byte shift result fits uint8
	}
	// context-tag bool-false/true: 0x28/0x29
	writeBool := func(tag uint8, val bool) []byte {
		ctrl := byte(0x28)
		if val {
			ctrl = 0x29
		}
		return []byte{ctrl, tag}
	}

	buf := make([]byte, 0, 4+len(rand32)+4+3+2+1)
	buf = append(buf, controlAnonStruct)
	buf = append(buf, writeOctets1(1, rand32)...)
	buf = append(buf, writeUint16(2, uint16(sessionID))...)
	buf = append(buf, writeUint8(3, 0)...)
	buf = append(buf, writeBool(4, hasPBKDF)...)
	buf = append(buf, controlEndContainer)
	return buf
}

// fixedRandomSource returns a randomSource-compatible function that
// always yields the provided 32-byte value.
func fixedRandomSource(val [spake2.PBKDFRandomSize]byte) func() [spake2.PBKDFRandomSize]byte {
	return func() [spake2.PBKDFRandomSize]byte { return val }
}

// TestPaseAdapter_PBKDFMalformedRequestErrors — PBKDF parameters +
// empty payload must produce a non-nil decode-wrapping error.
func TestPaseAdapter_PBKDFMalformedRequestErrors(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterOn(nil)
	a.setPBKDFParams(1000, []byte("salt-16-bytes!!!"), 7)
	_, err := a.ProcessPBKDFParamRequest([]byte{})
	if err == nil {
		t.Fatal("expected non-nil error from malformed empty payload")
	}
}

// TestPaseAdapter_PBKDFRequestHappyPathWithoutParams — HasPBKDFParameters=false
// triggers a response that carries the Iterations + Salt of the PaseConfig.
func TestPaseAdapter_PBKDFRequestHappyPathWithoutParams(t *testing.T) {
	t.Parallel()
	const (
		iterations = uint32(1000)
		respSessID = uint16(7)
		initSessID = uint16(42)
	)
	salt := []byte("salt-16-bytes!!!")
	var fixed32 [spake2.PBKDFRandomSize]byte
	for i := range fixed32 {
		fixed32[i] = byte(i + 1)
	}
	var initRand [spake2.PBKDFRandomSize]byte
	for i := range initRand {
		initRand[i] = byte(i + 0x10)
	}

	a := newPaseAdapterOn(nil)
	a.setPBKDFParams(iterations, salt, datatype.SessionID(respSessID))
	a.cfg.random = fixedRandomSource(fixed32)

	payload := buildBridgeRequestPayload(initRand[:], datatype.SessionID(initSessID), false)
	opcode, respBytes, err := replyParts(a.ProcessPBKDFParamRequest(payload))
	if err != nil {
		t.Fatalf("ProcessPBKDFParamRequest: %v", err)
	}
	if opcode != mrp.SCOpcodePBKDFParamResponse {
		t.Fatalf("opcode = 0x%02x, want 0x21", opcode)
	}
	if len(respBytes) == 0 {
		t.Fatal("response payload is empty")
	}
	resp, err := spake2.DecodePBKDFParamResponse(respBytes)
	if err != nil {
		t.Fatalf("DecodePBKDFParamResponse: %v", err)
	}
	if !bytes.Equal(resp.InitiatorRandom, initRand[:]) {
		t.Fatalf("InitiatorRandom mismatch: got %x, want %x", resp.InitiatorRandom, initRand)
	}
	if resp.ResponderSessionID != datatype.SessionID(respSessID) {
		t.Fatalf("ResponderSessionID = %d, want %d", resp.ResponderSessionID, respSessID)
	}
	if resp.Parameters == nil {
		t.Fatal("Parameters is nil, want non-nil (HasPBKDFParameters=false)")
	}
	if resp.Parameters.Iterations != iterations {
		t.Fatalf("Iterations = %d, want %d", resp.Parameters.Iterations, iterations)
	}
	if !bytes.Equal(resp.Parameters.Salt, salt) {
		t.Fatalf("Salt mismatch: got %x, want %x", resp.Parameters.Salt, salt)
	}
}

// TestPaseAdapter_PBKDFRequestHappyPathWithParams — HasPBKDFParameters=true
// means the commissioner already knows the params; response omits them.
func TestPaseAdapter_PBKDFRequestHappyPathWithParams(t *testing.T) {
	t.Parallel()
	var fixed32 [spake2.PBKDFRandomSize]byte
	for i := range fixed32 {
		fixed32[i] = byte(i + 0x20)
	}
	var initRand [spake2.PBKDFRandomSize]byte
	for i := range initRand {
		initRand[i] = byte(i + 0x30)
	}

	a := newPaseAdapterOn(nil)
	a.setPBKDFParams(1000, []byte("salt-16-bytes!!!"), 5)
	a.cfg.random = fixedRandomSource(fixed32)

	payload := buildBridgeRequestPayload(initRand[:], 99, true)
	_, respBytes, err := replyParts(a.ProcessPBKDFParamRequest(payload))
	if err != nil {
		t.Fatalf("ProcessPBKDFParamRequest: %v", err)
	}
	resp, err := spake2.DecodePBKDFParamResponse(respBytes)
	if err != nil {
		t.Fatalf("DecodePBKDFParamResponse: %v", err)
	}
	if resp.Parameters != nil {
		t.Fatalf("Parameters = %+v, want nil (HasPBKDFParameters=true)", resp.Parameters)
	}
}

// TestPaseAdapter_PBKDFRandomSourceOverride — an injected randomSource is a
// known pattern; decoded ResponderRandom must match it exactly.
func TestPaseAdapter_PBKDFRandomSourceOverride(t *testing.T) {
	t.Parallel()
	var known [spake2.PBKDFRandomSize]byte
	for i := range known {
		known[i] = byte(0xCC)
	}
	var initRand [spake2.PBKDFRandomSize]byte
	for i := range initRand {
		initRand[i] = byte(i + 1)
	}

	a := newPaseAdapterOn(nil)
	a.setPBKDFParams(2000, []byte("another-16-byte!"), 9)
	a.cfg.random = fixedRandomSource(known)

	payload := buildBridgeRequestPayload(initRand[:], 11, false)
	_, respBytes, err := replyParts(a.ProcessPBKDFParamRequest(payload))
	if err != nil {
		t.Fatalf("ProcessPBKDFParamRequest: %v", err)
	}
	resp, err := spake2.DecodePBKDFParamResponse(respBytes)
	if err != nil {
		t.Fatalf("DecodePBKDFParamResponse: %v", err)
	}
	if !bytes.Equal(resp.ResponderRandom, known[:]) {
		t.Fatalf("ResponderRandom = %x, want %x", resp.ResponderRandom, known)
	}
}

// TestPaseAdapter_PBKDFSaltDefensiveCopy: the adapter states the salt it was
// made with, whatever the host does with its slice afterwards.
func TestPaseAdapter_PBKDFSaltDefensiveCopy(t *testing.T) {
	t.Parallel()
	salt := []byte("salt-16-bytes!!!")
	wantSalt := append([]byte(nil), salt...) // snapshot before mutation

	var fixed32 [spake2.PBKDFRandomSize]byte
	for i := range fixed32 {
		fixed32[i] = byte(i + 5)
	}
	var initRand [spake2.PBKDFRandomSize]byte
	for i := range initRand {
		initRand[i] = byte(i + 0x40)
	}

	a := NewPaseAdapter(PaseConfig{Iterations: 1000, Salt: salt, SessionID: 2, random: fixedRandomSource(fixed32)})

	// The host's slice changes after the adapter was made.
	for i := range salt {
		salt[i] = 0x00
	}

	payload := buildBridgeRequestPayload(initRand[:], 0, false)
	_, respBytes, err := replyParts(a.ProcessPBKDFParamRequest(payload))
	if err != nil {
		t.Fatalf("ProcessPBKDFParamRequest: %v", err)
	}
	resp, err := spake2.DecodePBKDFParamResponse(respBytes)
	if err != nil {
		t.Fatalf("DecodePBKDFParamResponse: %v", err)
	}
	if resp.Parameters == nil {
		t.Fatal("Parameters is nil")
	}
	if !bytes.Equal(resp.Parameters.Salt, wantSalt) {
		t.Fatalf("Salt = %x, want %x (defensive copy broken)", resp.Parameters.Salt, wantSalt)
	}
}

// TestOperationalSessionLookup_ManagerIntegration — opens a real PASE
// session via operational.Manager and verifies Lookup can retrieve it.
func TestOperationalSessionLookup_ManagerIntegration(t *testing.T) {
	t.Parallel()
	mgr := operational.NewManager(bridgeNoopResumptionStore{})
	secret := make([]byte, 16)
	for i := range secret {
		secret[i] = byte(i + 1)
	}
	entry, err := openPaseFresh(mgr, 1, 2, 0, secret)
	if err != nil {
		t.Fatalf("OpenFromPase: %v", err)
	}

	l := mustSessionLookup(t, func(id datatype.SessionID) (*channel.Session, bool) {
		e, lookupErr := mgr.Get(id)
		if lookupErr != nil {
			return nil, false
		}
		return e.Session(), true
	}, noDescriptor, SessionResolvers{})

	sess, ok := l.Lookup(entry.SessionID())
	if !ok || sess == nil {
		t.Fatalf("Lookup(%d) = (%v, %v), want non-nil session and true", entry.SessionID(), sess, ok)
	}
	// Unregistered ID must miss.
	_, ok = l.Lookup(entry.SessionID() + 1)
	if ok {
		t.Fatal("Lookup for unregistered ID must return false")
	}
}

// --- PaseConfig.Verifier tests ---

// newVerifierFactory returns a factory function that builds a fresh
// spake2.Verifier for passcode 20202021 + canonical salt each call and
// increments counter.
func newVerifierFactory(t *testing.T, counter *atomic.Int32) func(context []byte) *spake2.Verifier {
	t.Helper()
	const (
		passcode   = uint32(20202021)
		iterations = 1000
	)
	salt := []byte("SPAKE2P Key Salt")
	return func(context []byte) *spake2.Verifier {
		if counter != nil {
			counter.Add(1)
		}
		vc, err := spake2.NewVerifierContext(passcode, salt, iterations)
		if err != nil {
			// factory must not fail in tests; if it does the test is broken
			panic("newVerifierFactory: NewVerifierContext: " + err.Error())
		}
		// Tests that don't run a PBKDFParam round still get the
		// literal context — the factory tolerates an empty context
		// argument from those callers.
		if len(context) == 0 {
			context = []byte(spake2.MatterContext)
		}
		return spake2.NewVerifier(vc, nil, nil, context)
	}
}

// TestPaseAdapter_FactoryInvokedPerPake1 verifies that NewPaseAdapter
// invokes the factory exactly once per ProcessPake1 call (not at construction).
func TestPaseAdapter_FactoryInvokedPerPake1(t *testing.T) {
	t.Parallel()
	var counter atomic.Int32
	factory := newVerifierFactory(t, &counter)

	// Factory must not be called at construction time.
	a := NewPaseAdapter(PaseConfig{Verifier: factory})
	if counter.Load() != 0 {
		t.Fatalf("factory called %d times at construction, want 0", counter.Load())
	}

	// First ProcessPake1 call.
	if _, _, err := paseRoundTrip(t, a); err != nil {
		t.Fatalf("first paseRoundTrip: %v", err)
	}
	if counter.Load() != 1 {
		t.Errorf("factory call count after first Pake1 = %d, want 1", counter.Load())
	}

	// Second ProcessPake1 call via a fresh round trip.
	// Re-create the adapter from the same factory to allow a second full exchange.
	a2 := NewPaseAdapter(PaseConfig{Verifier: factory})
	if _, _, err := paseRoundTrip(t, a2); err != nil {
		t.Fatalf("second paseRoundTrip: %v", err)
	}
	if counter.Load() != 2 {
		t.Errorf("factory call count after second Pake1 = %d, want 2", counter.Load())
	}
}

// TestPaseAdapter_Pake3WithoutPake1Errors verifies that ProcessPake3 on a
// freshly constructed adapter (no Pake1 yet) is refused as out of order.
func TestPaseAdapter_Pake3WithoutPake1Errors(t *testing.T) {
	t.Parallel()
	a := NewPaseAdapter(PaseConfig{Verifier: newVerifierFactory(t, nil)})
	_, err := a.ProcessPake3([]byte{0x01, 0x02})
	if !errors.Is(err, errPaseStepOutOfOrder) {
		t.Fatalf("ProcessPake3 without preceding Pake1: %v, want errPaseStepOutOfOrder", err)
	}
}

// TestPaseAdapter_Pake3SuccessClearsVerifier verifies that after a
// successful Pake3 the pairing is over: another Pake3 is out of order.
func TestPaseAdapter_Pake3SuccessClearsVerifier(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterWithVerifier(t)

	// Successful round trip.
	if _, _, err := paseRoundTrip(t, a); err != nil {
		t.Fatalf("paseRoundTrip: %v", err)
	}

	if _, err := a.ProcessPake3([]byte{0x01, 0x02}); !errors.Is(err, errPaseStepOutOfOrder) {
		t.Fatalf("a Pake3 after the pairing: %v, want errPaseStepOutOfOrder", err)
	}
}

// TestPaseAdapter_Pake3FailureClearsVerifier verifies that a failed Pake3
// (malformed cA bytes) ends the pairing: the next Pake3 is out of order,
// not checked against the last one's state.
func TestPaseAdapter_Pake3FailureClearsVerifier(t *testing.T) {
	t.Parallel()
	a := newPaseAdapterWithVerifier(t)

	// Drive Pake1 so the verifier is set (use a one-shot helper that
	// only calls ProcessPake1 and skips Pake2 consumer steps).
	// Run the PBKDF round first so the adapter's context is primed —
	// ProcessPake1 errors otherwise per Matter §4.14.1.2 (Pake1 must
	// follow PBKDFParamRequest/Response).
	a.setPBKDFParams(1000, []byte("SPAKE2P Key Salt"), 1)
	a.cfg.random = func() [spake2.PBKDFRandomSize]byte { return [spake2.PBKDFRandomSize]byte{0x33} }
	initRand := bytes.Repeat([]byte{0x44}, spake2.PBKDFRandomSize)
	if _, err := a.ProcessPBKDFParamRequest(buildTestPBKDFParamRequest(t, initRand)); err != nil {
		t.Fatalf("ProcessPBKDFParamRequest: %v", err)
	}
	prover, err := spake2.NewProver(20202021, []byte("SPAKE2P Key Salt"), 1000, nil, nil, nil)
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

	// Send malformed Pake3 (wrong-length cA) → the decode error is
	// returned (handlePase turns it into the single StatusReport + a
	// brute-force count) and the verifier is cleared.
	badPake3 := spake2.EncodePake3([]byte{0xFF, 0xFE}) // wrong length
	opcode, body, err := replyParts(a.ProcessPake3(badPake3))
	if err == nil {
		t.Fatal("first bad Pake3 must return an error so handlePase counts the attempt")
	}
	if opcode != 0 || body != nil {
		t.Fatalf("first bad Pake3 returned opcode=0x%02X body_len=%d; want (0, nil)", opcode, len(body))
	}

	if _, err = a.ProcessPake3(badPake3); !errors.Is(err, errPaseStepOutOfOrder) {
		t.Fatalf("a Pake3 after the refused one: %v, want errPaseStepOutOfOrder", err)
	}
}

// TestPaseAdapterTakesEachStepOnce: a message the pairing does not take next
// is refused and ends the pairing: its verifier is closed, its transcript
// gone, and neither a Pake1 nor a Pake3 is taken before the next
// PBKDFParamRequest, which begins a pairing that completes.
func TestPaseAdapterTakesEachStepOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reach paseStage
		send  func(a *PaseAdapter) (mrp.HandshakeReply, error)
	}{
		"a Pake1 first":                       {paseAwaitRequest, func(a *PaseAdapter) (mrp.HandshakeReply, error) { return a.ProcessPake1(testPake1(t)) }},
		"a Pake3 first":                       {paseAwaitRequest, func(a *PaseAdapter) (mrp.HandshakeReply, error) { return a.ProcessPake3(nil) }},
		"a Pake3 after the PBKDFParamRequest": {paseAwaitPake1, func(a *PaseAdapter) (mrp.HandshakeReply, error) { return a.ProcessPake3(nil) }},
		"another Pake1":                       {paseAwaitPake3, func(a *PaseAdapter) (mrp.HandshakeReply, error) { return a.ProcessPake1(testPake1(t)) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var made, closed atomic.Int32
			a := NewPaseAdapter(PaseConfig{Verifier: newVerifierFactory(t, &made)})
			a.cfg.verifierClosed = func(*spake2.Verifier) { closed.Add(1) }
			a.setPBKDFParams(1000, []byte("SPAKE2P Key Salt"), 1)
			if tc.reach >= paseAwaitPake1 {
				if _, err := a.ProcessPBKDFParamRequest(freshPBKDFParamRequest(t)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.reach >= paseAwaitPake3 {
				if _, err := a.ProcessPake1(testPake1(t)); err != nil {
					t.Fatal(err)
				}
			}
			before := made.Load()
			reply, err := tc.send(a)
			if !errors.Is(err, errPaseStepOutOfOrder) || reply.Payload != nil {
				t.Fatalf("reply opcode %#x, err %v; want no reply, errPaseStepOutOfOrder", reply.Opcode, err)
			}
			if a.stage != paseAwaitRequest || a.verifier != nil || a.request != nil || a.response != nil {
				t.Errorf("stage %d, verifier %v, transcript %d+%d bytes; want nothing left", a.stage, a.verifier != nil, len(a.request), len(a.response))
			}
			for what, send := range map[string]func([]byte) (mrp.HandshakeReply, error){"Pake1": a.ProcessPake1, "Pake3": a.ProcessPake3} {
				if _, err := send(testPake1(t)); !errors.Is(err, errPaseStepOutOfOrder) {
					t.Errorf("a %s after the refusal: %v, want errPaseStepOutOfOrder", what, err)
				}
			}
			if made.Load() != before || closed.Load() != before {
				t.Errorf("verifiers made %d, closed %d; want %d of each", made.Load(), closed.Load(), before)
			}
			if _, _, err := paseRoundTrip(t, a); err != nil {
				t.Errorf("the next pairing: %v", err)
			}
		})
	}
}

// testPake1 is a well-formed Pake1 of a commissioner of its own.
func testPake1(t *testing.T) []byte {
	t.Helper()
	prover, err := spake2.NewProver(20202021, []byte("SPAKE2P Key Salt"), 1000, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pA, err := prover.GeneratePake1()
	if err != nil {
		t.Fatal(err)
	}
	return spake2.EncodePake1(pA)
}

// TestPaseAdapter_ClosesTheVerifiersItDrops: the adapter closes each
// verifier its factory made when the handshake ends — after a confirmed
// Pake3 and after a refused message — so Ke
// and the handshake's secrets are overwritten (spake2.Verifier.Close)
// rather than left to the collector (review II, R2-P5-port-01, W1-sec-05).
// The callback still receives the shared secret: it is a copy.
func TestPaseAdapter_ClosesTheVerifiersItDrops(t *testing.T) {
	t.Parallel()
	observe := func(a *PaseAdapter) (made, closed *[]*spake2.Verifier) {
		made, closed = new([]*spake2.Verifier), new([]*spake2.Verifier)
		factory := newVerifierFactory(t, nil)
		a.cfg.Verifier = func(c []byte) *spake2.Verifier {
			v := factory(c)
			*made = append(*made, v)
			return v
		}
		a.cfg.verifierClosed = func(v *spake2.Verifier) { *closed = append(*closed, v) }
		return made, closed
	}

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		a := NewPaseAdapter(PaseConfig{})
		made, closed := observe(a)
		var secret []byte
		a.setOnEstablished(func(est PaseEstablished) error { secret = est.SharedSecret; return nil })
		if _, _, err := paseRoundTrip(t, a); err != nil {
			t.Fatal(err)
		}
		if len(*made) != 1 || len(*closed) != 1 || (*closed)[0] != (*made)[0] {
			t.Fatalf("made %d, closed %d verifiers; want the one closed", len(*made), len(*closed))
		}
		if (*made)[0].SharedSecret() != nil {
			t.Fatal("the verifier still yields Ke after the handshake ended")
		}
		if len(secret) == 0 || bytes.Equal(secret, make([]byte, len(secret))) {
			t.Fatalf("the callback's shared secret %x was overwritten", secret)
		}
	})

	t.Run("refused Pake3", func(t *testing.T) {
		t.Parallel()
		a := NewPaseAdapter(PaseConfig{})
		made, closed := observe(a)
		pake3 := paseHandshakeToPake3(t, a)
		pake3[len(pake3)-2] ^= 0xFF // inside cA: the key confirmation fails
		if _, err := a.ProcessPake3(pake3); err == nil {
			t.Fatal("a corrupted Pake3 was accepted")
		}
		if len(*made) != 1 || len(*closed) != 1 || (*closed)[0] != (*made)[0] {
			t.Fatalf("made %d, closed %d verifiers; want the one closed", len(*made), len(*closed))
		}
	})

	t.Run("refused Pake1", func(t *testing.T) {
		t.Parallel()
		a := NewPaseAdapter(PaseConfig{})
		made, closed := observe(a)
		a.setPBKDFParams(1000, []byte("SPAKE2P Key Salt"), 1)
		if _, err := a.ProcessPBKDFParamRequest(buildTestPBKDFParamRequest(t, bytes.Repeat([]byte{0x44}, spake2.PBKDFRandomSize))); err != nil {
			t.Fatal(err)
		}
		if _, err := a.ProcessPake1([]byte{0x15, 0x18}); err == nil {
			t.Fatal("a malformed Pake1 was accepted")
		}
		if len(*made) != 1 || len(*closed) != 1 || (*closed)[0] != (*made)[0] {
			t.Fatalf("made %d, closed %d verifiers; want the one closed", len(*made), len(*closed))
		}
	})

	t.Run("ended by another Pake1", func(t *testing.T) {
		t.Parallel()
		a := NewPaseAdapter(PaseConfig{})
		made, closed := observe(a)
		_ = paseHandshakeToPake3(t, a) // Pake1 answered, Pake3 not sent
		if _, err := a.ProcessPake1(testPake1(t)); err == nil {
			t.Fatal("another Pake1 was accepted")
		}
		if len(*made) != 1 || len(*closed) != 1 || (*closed)[0] != (*made)[0] {
			t.Fatalf("made %d, closed %d verifiers; want the one closed", len(*made), len(*closed))
		}
	})
}

// TestPaseProviderDropClosesTheVerifier: a provider that lets an adapter go
// in the middle of its handshake — Forget (the 60 s exchange timeout calls
// it), Reset — ends the handshake: the verifier the adapter holds after
// Pake1 is closed, as at every other end of a handshake.
func TestPaseProviderDropClosesTheVerifier(t *testing.T) {
	t.Parallel()
	for _, drop := range []struct {
		name string
		do   func(p *PerExchangePaseProvider, key HandshakeKey)
	}{
		{"Forget", func(p *PerExchangePaseProvider, key HandshakeKey) { p.Forget(key) }},
		{"Reset", func(p *PerExchangePaseProvider, _ HandshakeKey) { p.Reset() }},
	} {
		t.Run(drop.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var closed []*spake2.Verifier
			provider := NewPerExchangePaseProvider(func() *PaseAdapter {
				a := newPaseAdapterWithVerifier(t)
				a.cfg.verifierClosed = func(v *spake2.Verifier) {
					mu.Lock()
					closed = append(closed, v)
					mu.Unlock()
				}
				return a
			})
			key := HandshakeKey{InitiatorNodeID: 0x77, ExchangeID: 0x4242}
			h := provider.Resolve(key)
			a, ok := h.(*PaseAdapter)
			if !ok {
				t.Fatalf("provider resolved %T", h)
			}
			_ = paseHandshakeToPake3(t, a) // Pake1 answered: the adapter holds a verifier
			drop.do(provider, key)
			mu.Lock()
			defer mu.Unlock()
			if len(closed) != 1 {
				t.Fatalf("verifiers closed on %s: %d, want 1", drop.name, len(closed))
			}
		})
	}
}

// TestPaseAdapter_PBKDFParamsNeedBoth: the PBKDFParamResponse needs both
// an iteration count and a salt; with either one missing the adapter
// answers ErrPBKDFParamsMissing (R2-P6-test-0819).
func TestPaseAdapter_PBKDFParamsNeedBoth(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		iterations uint32
		salt       []byte
	}{{"no salt", 1000, nil}, {"no iterations", 0, []byte("SPAKE2P Key Salt")}} {
		a := newPaseAdapterOn(nil)
		a.setPBKDFParams(c.iterations, c.salt, 1)
		if _, err := a.ProcessPBKDFParamRequest([]byte{}); !errors.Is(err, ErrPBKDFParamsMissing) {
			t.Errorf("%s: err = %v, want ErrPBKDFParamsMissing", c.name, err)
		}
	}
}
