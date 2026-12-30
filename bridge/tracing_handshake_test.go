// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// tracePaseHandler answers every PASE step with a well-formed reply of its
// opcode; its Pake3 ends the handshake with the success report, or with
// pake3Err.
type tracePaseHandler struct{ pake3Err error }

func (tracePaseHandler) ProcessPBKDFParamRequest([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodePBKDFParamResponse, Payload: []byte{0x15, 0x18}}, nil
}

func (tracePaseHandler) ProcessPake1([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodePake2, Payload: []byte{0x15, 0x18}}, nil
}

func (h tracePaseHandler) ProcessPake3([]byte) (mrp.HandshakeReply, error) {
	if h.pake3Err != nil {
		return mrp.HandshakeReply{}, h.pake3Err
	}
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)}, nil
}

// drivePase sends the three PASE steps of exchange through the router and
// returns the error of each.
func drivePase(b *Bridge, exchange datatype.ExchangeID) [3]error {
	var errs [3]error
	for i, op := range []mrp.SCOpcode{mrp.SCOpcodePBKDFParamRequest, mrp.SCOpcodePake1, mrp.SCOpcodePake3} {
		errs[i] = b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(op, exchange, false, 0)}, []byte{0x15, 0x18})
	}
	return errs
}

// oneSpan returns the one span named name rec holds, failing t otherwise.
func oneSpan(t *testing.T, rec *tracetest.Recorder, name string) tracetest.Record {
	t.Helper()
	spans := rec.Named(name)
	if len(spans) != 1 {
		t.Fatalf("%d %s spans, want 1: %+v", len(spans), name, rec.Spans())
	}
	return spans[0]
}

// expectEvents fails t unless s carries the events want, in order.
func expectEvents(t *testing.T, s tracetest.Record, want ...string) {
	t.Helper()
	got := make([]string, 0, len(s.Events))
	for _, e := range s.Events {
		got = append(got, e.Name)
	}
	if len(got) != len(want) {
		t.Fatalf("%s events %v, want %v", s.Name, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s events %v, want %v", s.Name, got, want)
		}
	}
}

// expectAttr fails t unless s carries key with the value want.
func expectAttr(t *testing.T, s tracetest.Record, key string, want slog.Value) {
	t.Helper()
	got, ok := s.Attrs[key]
	if !ok || !got.Equal(want) {
		t.Fatalf("%s attribute %s = %v (set %v), want %v", s.Name, key, got, ok, want)
	}
}

// expectEnded fails t unless s ended, failed with an error that is want —
// or did not fail, for a nil want.
func expectEnded(t *testing.T, s tracetest.Record, want error) {
	t.Helper()
	if !s.Ended {
		t.Fatalf("%s span not ended", s.Name)
	}
	switch {
	case want == nil && s.Err != nil:
		t.Fatalf("%s span failed with %v, want an established handshake", s.Name, s.Err)
	case want != nil && !errors.Is(s.Err, want):
		t.Fatalf("%s span failed with %v, want %v", s.Name, s.Err, want)
	}
}

// TestPASESpanOfAnEstablishedHandshake: a PASE handshake the router answers
// is one server span from the PBKDFParamRequest to the established
// session, with an event per message, ended once.
func TestPASESpanOfAnEstablishedHandshake(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		openedWindow(t, b)
		rec := tracetest.New(t)
		b.AttachTracer(rec)
		b.attachSharedPaseHandler(tracePaseHandler{})
		for i, err := range drivePase(b, 7) {
			if err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
		}
		s := oneSpan(t, rec, contract.SpanPASE)
		if s.Kind != contract.SpanServer {
			t.Fatalf("PASE span kind %v, want server", s.Kind)
		}
		expectEvents(t, s, contract.SpanEventPBKDFParamRequest, contract.SpanEventPake1, contract.SpanEventPake3)
		expectAttr(t, s, contract.TraceSessionType, slog.StringValue("pase"))
		expectEnded(t, s, nil)
		rec.RequireEnded(t)
	})
}

// TestPASESpanOfAWrongPasscode: a Pake3 whose key confirmation does not
// verify fails the handshake, and its span with the handler's error.
func TestPASESpanOfAWrongPasscode(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		openedWindow(t, b)
		rec := tracetest.New(t)
		b.AttachTracer(rec)
		a := NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), Verifier: newVerifierFactory(t, nil)})
		a.setPBKDFParams(wrongPasscodeTestIterations, wrongPasscodeTestSalt(), 1)
		a.rand = fixedRandom{0x11}
		b.attachSharedPaseHandler(a)
		prover, err := spake2.NewProver(wrongPasscodeTestPasscode, wrongPasscodeTestSalt(), wrongPasscodeTestIterations, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		pA, err := prover.GeneratePake1()
		if err != nil {
			t.Fatal(err)
		}
		const exchange = datatype.ExchangeID(7)
		steps := []struct {
			op      mrp.SCOpcode
			payload []byte
		}{
			{mrp.SCOpcodePBKDFParamRequest, buildTestPBKDFParamRequest(t, bytes.Repeat([]byte{0x22}, spake2.PBKDFRandomSize))},
			{mrp.SCOpcodePake1, spake2.EncodePake1(pA)},
			{mrp.SCOpcodePake3, spake2.EncodePake3(wrongConfirmationTag())},
		}
		var last error
		for _, st := range steps {
			last = b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(st.op, exchange, false, 0)}, st.payload)
		}
		if last == nil {
			t.Fatal("the wrong-passcode Pake3 returned no error")
		}
		s := oneSpan(t, rec, contract.SpanPASE)
		expectEvents(t, s, contract.SpanEventPBKDFParamRequest, contract.SpanEventPake1, contract.SpanEventPake3)
		if !s.Ended || s.Err == nil || s.Err.Error() != last.Error() {
			t.Fatalf("PASE span ended %v with %v, want failed with the handler's %v", s.Ended, s.Err, last)
		}
		rec.RequireEnded(t)
	})
}

// TestPASESpanEnds: every path that ends a PASE handshake short of its
// session ends its span, failed — the claim's expiry, its take-over after
// it ran out, a repeated PBKDFParamRequest, a new acceptor, Stop.
func TestPASESpanEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, b *Bridge, clk *clocktest.Fake)
		want error
	}{
		{"claim expiry", func(_ *testing.T, _ *Bridge, clk *clocktest.Fake) {
			clk.Advance(pasePairingTimeout)
		}, errPASEExpired},
		{"take-over of a claim that ran out", func(t *testing.T, b *Bridge, _ *clocktest.Fake) {
			t.Helper()
			b.sc.agePaseClaim(-2 * pasePairingTimeout)
			if b.claimPase(scKey(8)) != paseClaimTaken {
				t.Fatal("the claim that ran out was not taken over")
			}
			b.releasePaseInFlight(scKey(8))
		}, errPASEExpired},
		{"repeated PBKDFParamRequest", func(t *testing.T, b *Bridge, _ *clocktest.Fake) {
			t.Helper()
			if b.claimPase(scKey(7)) != paseClaimRepeated {
				t.Fatal("the second request was not a repeated one")
			}
			b.endRepeatedPairing(inbound{src: loopbackSrc(), hdr: scHdr(), proto: scProto(mrp.SCOpcodePBKDFParamRequest, 7, false, 0)})
		}, errPASERepeated},
		{"new acceptor", func(_ *testing.T, b *Bridge, _ *clocktest.Fake) {
			b.attachSharedPaseHandler(tracePaseHandler{})
		}, errPASEEnded},
		{"Stop", func(t *testing.T, b *Bridge, _ *clocktest.Fake) {
			t.Helper()
			if err := b.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
		}, errHandshakeStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				clk := newFakeClock()
				b := newUnsecuredRigOn(t, clk).b
				rec := tracetest.New(t)
				b.AttachTracer(rec)
				if b.claimPase(scKey(7)) != paseClaimTaken {
					t.Fatal("claim not taken")
				}
				if open := rec.Open(); len(open) != 1 {
					t.Fatalf("%d open spans after the claim, want 1", len(open))
				}
				tc.end(t, b, clk)
				s := rec.Named(contract.SpanPASE)[0]
				expectEnded(t, s, tc.want)
				rec.RequireEnded(t)
			})
		})
	}
}

// beginTracedCASE is [beginCASE] on a bridge on clk that reports to rec.
func beginTracedCASE(t *testing.T, rec *tracetest.Recorder, clk *clocktest.Fake) *completedCase {
	t.Helper()
	c := prepareCASE(t, newUnsecuredRigOn(t, clk), clk)
	c.r.b.AttachTracer(rec)
	if err := c.controller.send(mrp.SCOpcodeSigma1, datatype.ExchangeID(completedCaseExchange), c.sigma1, nil); err != nil {
		t.Fatal(err)
	}
	var err error
	c.sigma2, c.sigma2Counter, _ = c.controller.recv(mrp.SCOpcodeSigma2, "Sigma2")
	if c.sigma3, err = c.initiator.ProcessSigma2Bytes(c.sigma2); err != nil {
		t.Fatal(err)
	}
	return c
}

// completeTracedCASE completes c's handshake with its Sigma3.
func completeTracedCASE(t *testing.T, c *completedCase) {
	t.Helper()
	if err := c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, &c.sigma2Counter); err != nil {
		t.Fatal(err)
	}
	c.report = c.expectReport(t, c.controller, mrp.GeneralStatusSuccess, "the report on Sigma3")
	if got := c.sessions.Load(); got != 1 {
		t.Fatalf("%d sessions installed, want 1", got)
	}
}

// TestCASESpanOfAnEstablishedHandshake: a CASE handshake the router answers
// is one server span from the Sigma1 to the Sigma3 that established the
// session, with the fabric the Sigma1 resolved and the session.
func TestCASESpanOfAnEstablishedHandshake(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rec := tracetest.New(t)
		c := beginTracedCASE(t, rec, newFakeClock())
		completeTracedCASE(t, c)
		s := oneSpan(t, rec, contract.SpanCASE)
		if s.Kind != contract.SpanServer {
			t.Fatalf("CASE span kind %v, want server", s.Kind)
		}
		expectEvents(t, s, contract.SpanEventSigma1, contract.SpanEventSigma2, contract.SpanEventSigma3)
		expectAttr(t, s, contract.TraceSessionType, slog.StringValue("case"))
		expectAttr(t, s, contract.TraceResumed, slog.BoolValue(false))
		expectAttr(t, s, contract.TraceFabricIndex, slog.IntValue(int(completedCaseFabricIndex)))
		expectAttr(t, s, contract.TraceSessionID, slog.IntValue(int(completedCaseSessionID)))
		expectEnded(t, s, nil)
		rec.RequireEnded(t)
	})
}

// TestCASESpanOfAResumption: a resumption is established at its Sigma1; its
// span ends there, resumed.
func TestCASESpanOfAResumption(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newUnsecuredRig(t)
		rec := tracetest.New(t)
		r.b.AttachTracer(rec)
		ipk := newCaseTestIPK(t)
		sigma1Bytes, secret, rid := buildResumeSigma1(t)
		provider := NewPerExchangeCaseProvider(func() *CaseAdapter {
			responder := sigma.ResponderConfig{
				SessionParameters: ownParameters(),
				Identity:          newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x2001,
				Resumption: &fakeResumptionStore{id: rid, secret: secret},
			}
			return NewCaseAdapter(CaseConfig{Responder: responder})
		})
		provider.OnEvict(r.b.ForgetSigma1Replied)
		r.b.AttachCaseHandlerProvider(provider)
		p := newPipelinePeer(t, r.b, r.net, 0xD00D)
		if err := p.send(mrp.SCOpcodeSigma1, 0x0400, sigma1Bytes, nil); err != nil {
			t.Fatal(err)
		}
		p.recv(mrp.SCOpcodeSigma2Resume, "Sigma2_Resume")
		s := oneSpan(t, rec, contract.SpanCASE)
		expectEvents(t, s, contract.SpanEventSigma1, contract.SpanEventSigma2)
		expectAttr(t, s, contract.TraceResumed, slog.BoolValue(true))
		expectEnded(t, s, nil)
		rec.RequireEnded(t)
	})
}

// TestCASESpanEnds: every path that ends a CASE handshake short of its
// session ends its span, failed — a Sigma1 that began nothing, a Sigma3
// the handler failed, the Sigma3 wait, the provider's eviction, Stop.
func TestCASESpanEnds(t *testing.T) {
	t.Parallel()
	t.Run("a Sigma1 for no fabric of the node", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			rec := tracetest.New(t)
			c := prepareCASE(t, newUnsecuredRigOn(t, clk), clk)
			c.r.b.AttachTracer(rec)
			// Answered with a failure report (NoSharedTrustRoots), no error.
			if err := c.controller.send(mrp.SCOpcodeSigma1, datatype.ExchangeID(completedCaseExchange), foreignSigma1(t), nil); err != nil {
				t.Fatal(err)
			}
			c.expectReport(t, c.controller, mrp.GeneralStatusFailure, "the foreign Sigma1")
			s := oneSpan(t, rec, contract.SpanCASE)
			expectEvents(t, s, contract.SpanEventSigma1)
			expectEnded(t, s, errHandshakeRefused)
			rec.RequireEnded(t)
		})
	})
	t.Run("a Sigma3 the handler failed", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rec := tracetest.New(t)
			c := beginTracedCASE(t, rec, newFakeClock())
			a, ok := c.provider.Resolve(HandshakeKey{InitiatorNodeID: datatype.NodeID(completedCaseInitiator), ExchangeID: datatype.ExchangeID(completedCaseExchange)}).(*CaseAdapter)
			if !ok {
				t.Fatal("no CASE adapter for the handshake")
			}
			pickup := errors.New("pickup refused")
			a.setOnEstablished(func(sigma.Established) error { return pickup })
			if err := c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, &c.sigma2Counter); err == nil {
				t.Fatal("the failed Sigma3 returned no error")
			}
			s := oneSpan(t, rec, contract.SpanCASE)
			expectEvents(t, s, contract.SpanEventSigma1, contract.SpanEventSigma2, contract.SpanEventSigma3)
			expectEnded(t, s, pickup)
			rec.RequireEnded(t)
		})
	})
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, c *completedCase, clk *clocktest.Fake)
		want error
	}{
		{"the Sigma3 wait", func(_ *testing.T, c *completedCase, clk *clocktest.Fake) {
			clk.Advance(c.r.b.CaseHandshakeLifetime())
		}, errCASETimeout},
		{"the provider's eviction", func(_ *testing.T, c *completedCase, _ *clocktest.Fake) {
			c.forgetAdapter()
		}, errHandshakeEvicted},
		{"Stop", func(t *testing.T, c *completedCase, _ *clocktest.Fake) {
			t.Helper()
			if err := c.r.b.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
		}, errHandshakeStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				clk := newFakeClock()
				rec := tracetest.New(t)
				c := beginTracedCASE(t, rec, clk)
				if open := rec.Open(); len(open) != 1 {
					t.Fatalf("%d open spans in the handshake, want 1", len(open))
				}
				tc.end(t, c, clk)
				expectEnded(t, oneSpan(t, rec, contract.SpanCASE), tc.want)
				rec.RequireEnded(t)
			})
		})
	}
}

// TestHandshakeSpansUnderAHostileTracer: a tracer that hands back nil,
// Background or a cancelled context, or records nothing, changes no
// handshake: PASE and CASE are established as without one, and every
// span ends.
func TestHandshakeSpansUnderAHostileTracer(t *testing.T) {
	t.Parallel()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		set  func(r *tracetest.Recorder)
	}{
		{"nil", func(r *tracetest.Recorder) {
			r.Return = func(context.Context, context.Context) context.Context { return nil }
		}},
		{"Background", func(r *tracetest.Recorder) {
			r.Return = func(context.Context, context.Context) context.Context { return context.Background() }
		}},
		{"cancelled", func(r *tracetest.Recorder) {
			r.Return = func(context.Context, context.Context) context.Context { return cancelled }
		}},
		{"not recording", func(r *tracetest.Recorder) { r.NotRecording = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b := newStartedBridge(t)
				openedWindow(t, b)
				rec := tracetest.New(t)
				tc.set(rec)
				b.AttachTracer(rec)
				b.attachSharedPaseHandler(tracePaseHandler{})
				for i, err := range drivePase(b, 7) {
					if err != nil {
						t.Fatalf("PASE step %d: %v", i, err)
					}
				}
				if b.sc.paseClaimNamed(scKey(7)) {
					t.Fatal("the established PASE handshake still holds its claim")
				}
				expectEnded(t, oneSpan(t, rec, contract.SpanPASE), nil)

				crec := tracetest.New(t)
				tc.set(crec)
				c := beginTracedCASE(t, crec, newFakeClock())
				completeTracedCASE(t, c)
				s := oneSpan(t, crec, contract.SpanCASE)
				expectEnded(t, s, nil)
				if rec.NotRecording && (len(s.Attrs) != 0 || len(s.Events) != 0) {
					t.Fatalf("a span that does not record got attributes %v and events %v", s.Attrs, s.Events)
				}
				rec.RequireEnded(t)
				crec.RequireEnded(t)
			})
		})
	}
}

// TestHandshakeTraceOffAllocatesNothing: without a tracer a PASE claim and
// its release, and every call on the absent span, allocate nothing (rule
// T5).
func TestHandshakeTraceOffAllocatesNothing(t *testing.T) {
	b := newStartedBridge(t)
	key := scKey(7)
	if n := testing.AllocsPerRun(100, func() {
		b.claimPase(key)
		b.paseTraceOf(key).event(contract.SpanEventPake1)
		b.releasePaseInFlight(key)
	}); n != 0 {
		t.Fatalf("a PASE claim and release without a tracer allocate %v times, want 0", n)
	}
	var tr *handshakeTrace
	if n := testing.AllocsPerRun(100, func() {
		tr = b.beginHandshakeTrace(contract.SpanCASE, "case", contract.SpanEventSigma1)
		caseTraceSigma1(tr, 1, false)
		tr.event(contract.SpanEventSigma2)
		b.endCaseTraceEstablished(tr, 1)
		tr.end(errCASEEnded)
		_ = tr.context(context.Background())
	}); n != 0 {
		t.Fatalf("the span calls of a CASE handshake without a tracer allocate %v times, want 0", n)
	}
}
