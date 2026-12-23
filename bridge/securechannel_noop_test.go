// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// White-box tests for noopPaseHandler, noopCaseHandler, and
// resolveCaseHandler. Lives in package bridge to access unexported types.

import (
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// ─── noopPaseHandler ──────────────────────────────────────────────────────────

func TestNoopPaseHandler_ProcessPBKDFParamRequest(t *testing.T) {
	t.Parallel()
	h := noopPaseHandler{}
	_, err := h.ProcessPBKDFParamRequest(nil)
	if !errors.Is(err, ErrPaseHandlerMissing) {
		t.Errorf("expected ErrPaseHandlerMissing, got %v", err)
	}
}

func TestNoopPaseHandler_ProcessPake1(t *testing.T) {
	t.Parallel()
	h := noopPaseHandler{}
	_, err := h.ProcessPake1(nil)
	if !errors.Is(err, ErrPaseHandlerMissing) {
		t.Errorf("expected ErrPaseHandlerMissing, got %v", err)
	}
}

func TestNoopPaseHandler_ProcessPake3(t *testing.T) {
	t.Parallel()
	h := noopPaseHandler{}
	_, err := h.ProcessPake3(nil)
	if !errors.Is(err, ErrPaseHandlerMissing) {
		t.Errorf("expected ErrPaseHandlerMissing, got %v", err)
	}
}

// ─── noopCaseHandler ──────────────────────────────────────────────────────────

func TestNoopCaseHandler_ProcessSigma1(t *testing.T) {
	t.Parallel()
	h := noopCaseHandler{}
	_, err := h.ProcessSigma1(nil)
	if !errors.Is(err, ErrCaseHandlerMissing) {
		t.Errorf("expected ErrCaseHandlerMissing, got %v", err)
	}
}

func TestNoopCaseHandler_ProcessSigma3(t *testing.T) {
	t.Parallel()
	h := noopCaseHandler{}
	_, err := h.ProcessSigma3(nil)
	if !errors.Is(err, ErrCaseHandlerMissing) {
		t.Errorf("expected ErrCaseHandlerMissing, got %v", err)
	}
}

func TestNoopCaseHandler_ProcessSigma2Resume(t *testing.T) {
	t.Parallel()
	h := noopCaseHandler{}
	_, err := h.ProcessSigma2Resume(nil)
	if !errors.Is(err, ErrCaseHandlerMissing) {
		t.Errorf("expected ErrCaseHandlerMissing, got %v", err)
	}
}

// ─── resolveCaseHandler ───────────────────────────────────────────────────────

func TestResolveCaseHandler_NoProvider_ReturnsNoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		if h := b.resolveCaseHandler(onExchange(1)); h != (noopCaseHandler{}) {
			t.Errorf("expected the noop handler, got %T", h)
		}
	})
}

func TestResolveCaseHandler_ProviderAnswers(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		fromProvider := &recordingCaseHandler{}
		b.AttachCaseHandlerProvider(caseHandlerFunc(func(_ HandshakeKey) CaseHandler { return fromProvider }))
		h := b.resolveCaseHandler(onExchange(1))
		if h != fromProvider {
			t.Errorf("expected provider result, got %T", h)
		}
	})
}

func TestResolveCaseHandler_ProviderReturningNilReturnsNoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.AttachCaseHandlerProvider(caseHandlerFunc(func(_ HandshakeKey) CaseHandler { return nil }))
		if h := b.resolveCaseHandler(onExchange(1)); h != (noopCaseHandler{}) {
			t.Errorf("nil provider result: expected the noop handler, got %T", h)
		}
	})
}

// TestNoAcceptorRefusesEveryHandshakeOpcode: without a provider, or with
// one that returns nil, every PASE and CASE opcode that reaches a handler —
// a Pake1 or Pake3 of a handshake that holds the PASE claim, a Sigma3 of a
// begun record — fails with ErrPaseHandlerMissing or ErrCaseHandlerMissing,
// leaves no Sigma1 record and sends no reply. A PBKDFParamRequest without a
// PASE provider reaches none: it is answered InvalidParameter
// (TestPBKDFParamRequestOnAClosedWindowIsAnsweredInvalidParam).
func TestNoAcceptorRefusesEveryHandshakeOpcode(t *testing.T) {
	t.Parallel()
	for _, wiring := range []struct {
		name   string
		attach func(b *Bridge)
	}{
		{"no provider", func(*Bridge) {}},
		{"providers returning nil", func(b *Bridge) {
			b.AttachPaseHandlerProvider(func(HandshakeKey) PaseHandler { return nil })
			b.AttachCaseHandlerProvider(caseHandlerFunc(func(HandshakeKey) CaseHandler { return nil }))
		}},
	} {
		for _, tc := range []struct {
			name   string
			opcode mrp.SCOpcode
			want   error
		}{
			{"PBKDFParamRequest", mrp.SCOpcodePBKDFParamRequest, ErrPaseHandlerMissing},
			{"Pake1", mrp.SCOpcodePake1, ErrPaseHandlerMissing},
			{"Pake3", mrp.SCOpcodePake3, ErrPaseHandlerMissing},
			{"Sigma1", mrp.SCOpcodeSigma1, ErrCaseHandlerMissing},
			{"Sigma3", mrp.SCOpcodeSigma3, ErrCaseHandlerMissing},
		} {
			if wiring.name == "no provider" && tc.opcode == mrp.SCOpcodePBKDFParamRequest {
				continue
			}
			t.Run(wiring.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					b := newStartedBridge(t)
					b.AttachAckTracker(mrp.NewAckTracker(50 * time.Millisecond))
					wiring.attach(b)
					const exchange = uint16(5)
					switch tc.opcode {
					case mrp.SCOpcodePake1:
						beginPaseAt(t, b, scKey(datatype.ExchangeID(exchange)), paseAwaitPake1)
					case mrp.SCOpcodePake3:
						beginPaseAt(t, b, scKey(datatype.ExchangeID(exchange)), paseAwaitPake3)
					case mrp.SCOpcodeSigma3:
						b.markSigma1Replied(scKey(datatype.ExchangeID(exchange)), sha256.Sum256([]byte("Sigma1")))
					default:
					}
					err := b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(tc.opcode, datatype.ExchangeID(exchange), false, 0), []byte{0x15, 0x18})
					if !errors.Is(err, tc.want) {
						t.Fatalf("dispatch %v, want %v", err, tc.want)
					}
					b.mu.RLock()
					records := b.sc.recordCount()
					b.mu.RUnlock()
					if records != 0 {
						t.Fatalf("%d Sigma1 records held, want none", records)
					}
					if got := pendingOnUnsecuredExchange(b, datatype.ExchangeID(exchange)); got != 0 {
						t.Fatalf("%d replies wait for an acknowledgement, want none", got)
					}
				})
			})
		}
	}
}

// TestSigma3WithoutABegunRecordAsksNoProvider: a Sigma3 on a key no Sigma1
// began reaches no handler — the provider is not asked for one — and is
// answered with nothing (review II, R2-P4-nw-01).
func TestSigma3WithoutABegunRecordAsksNoProvider(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		b.AttachAckTracker(mrp.NewAckTracker(50 * time.Millisecond))
		h := &recordingCaseHandler{}
		var asked int
		b.AttachCaseHandlerProvider(caseHandlerFunc(func(HandshakeKey) CaseHandler { asked++; return h }))
		const exchange = uint16(6)
		if err := b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodeSigma3, datatype.ExchangeID(exchange), false, 0), []byte{0x15, 0x18}); err != nil {
			t.Fatalf("dispatch %v, want nil", err)
		}
		if asked != 0 || h.sigma3Calls.Load() != 0 {
			t.Fatalf("the provider was asked %d times and the handler handed %d Sigma3s, want none", asked, h.sigma3Calls.Load())
		}
		if got := pendingOnUnsecuredExchange(b, datatype.ExchangeID(exchange)); got != 0 {
			t.Fatalf("%d replies wait for an acknowledgement, want none", got)
		}
	})
}

// caseHandlerFunc is a [CaseHandlerProvider] from a bare resolve function
// that never evicts: the tests' stand-in for a provider whose handlers
// they own.
type caseHandlerFunc func(key HandshakeKey) CaseHandler

func (f caseHandlerFunc) Resolve(key HandshakeKey) CaseHandler { return f(key) }

func (caseHandlerFunc) OnEvict(func(HandshakeKey)) func() { return func() {} }
