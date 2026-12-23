// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"crypto/sha256"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// The tests of this file hold #692: a CASE handshake's record and the
// provider's adapter end by the handshake's own events — the success
// report's acknowledgement or give-up, the Sigma3 wait, the final wait
// after a Sigma2's give-up, a resumption's wait for the initiator's Success
// — not at the provider's TTL. The rule and its matter.js sources are
// [Bridge.endSigma1RecordIfOver], [Bridge.sigma1DeadlineExpired],
// [Bridge.unsecuredReplyAcknowledged] and [Bridge.unsecuredReplyGivenUp].

// stepTo moves clk to target one armed instant at a time, the bubble
// settling after each, so a record's deadline and the ACK pump's work fire
// as they would on the wall clock (the stepping of client/peer's rig507).
func stepTo(clk *clocktest.Fake, target time.Time) {
	for {
		next, ok := clk.Next()
		if !ok || next.After(target) {
			break
		}
		clk.AdvanceToNext()
		synctest.Wait()
	}
	if d := target.Sub(clk.Now()); d > 0 {
		clk.Advance(d)
	}
	synctest.Wait()
}

// tickStep moves clk by [tickStepSize] and ticks b's retransmission table
// at the new reading, as the ACK pump does.
func tickStep(b *Bridge, clk *clocktest.Fake) {
	stepTo(clk, clk.Now().Add(tickStepSize))
	b.tickOutboundReliable(b.outboundReliable, clk.Now())
	synctest.Wait()
}

// tickStepSize is the resolution of [tickStep].
const tickStepSize = 10 * time.Millisecond

// drain reads and drops what already reached p: here the retransmissions
// of a reply.
func drain(p *pipelinePeer) {
	buf := make([]byte, 1500)
	for {
		_ = p.conn.SetReadDeadline(time.Now().Add(time.Millisecond))
		if _, _, err := p.conn.ReadFromUDP(buf); err != nil {
			return
		}
	}
}

// caseKey is the handshake key of [completeCASE]'s handshake.
var caseKey = HandshakeKey{InitiatorNodeID: datatype.NodeID(completedCaseInitiator), ExchangeID: datatype.ExchangeID(completedCaseExchange)}

// recordDeadline returns the deadline armed on key's record, nil for none
// or no record.
func recordDeadline(b *Bridge, key HandshakeKey) clock.Timer {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.sc.recordAt(key).deadline
}

// expectEnded fails t unless the handshake's record and adapter are gone
// and released staked ids were returned.
func (c *completedCase) expectEnded(t *testing.T, released int32, when string) {
	t.Helper()
	if c.recordHeld() {
		t.Fatalf("%s: the record is still held", when)
	}
	if got := c.provider.Active(); got != 0 {
		t.Fatalf("%s: the provider holds %d adapters, want 0", when, got)
	}
	if got := c.released.Load(); got != released {
		t.Fatalf("%s: %d staked ids returned, want %d", when, got, released)
	}
}

// expectHeld fails t unless the handshake's record and adapter stand.
func (c *completedCase) expectHeld(t *testing.T, when string) {
	t.Helper()
	if !c.recordHeld() || c.provider.Active() != 1 {
		t.Fatalf("%s: record held %v, %d adapters; want the record and its adapter", when, c.recordHeld(), c.provider.Active())
	}
}

// dropRepliesSilently takes the handshake's replies off the retransmission
// table without an event, as an eviction from the full table does
// ([unsecuredEntryLimit]).
func dropRepliesSilently(b *Bridge, key HandshakeKey) {
	b.outboundReliable.abandonUnsecuredExchange(key)
}

// beginCASEOn is [beginCASE] on a bridge on the fake clock clk.
func beginCASEOn(t *testing.T, clk *clocktest.Fake) *completedCase {
	t.Helper()
	return beginCASE(t, newUnsecuredRigOn(t, clk), clk)
}

// completeCASEOn is [completeCASE] on a bridge on the fake clock clk.
func completeCASEOn(t *testing.T, clk *clocktest.Fake) *completedCase {
	t.Helper()
	c := beginCASEOn(t, clk)
	if err := c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, &c.sigma2Counter); err != nil {
		t.Fatal(err)
	}
	c.report = c.expectReport(t, c.controller, mrp.GeneralStatusSuccess, "the report on Sigma3")
	return c
}

func newFakeClock() *clocktest.Fake { return clocktest.New(time.Unix(1_700_000_000, 0)) }

// caseOverConn runs prepareCASE's handshake over a TCP connection the
// bridge accepted: msgs are what the bridge wrote to it.
type caseOverConn struct {
	*completedCase
	conn    *fakeConn
	route   net.Addr
	counter datatype.MessageCounter
}

func newCASEOverConn(t *testing.T, clk *clocktest.Fake) *caseOverConn {
	t.Helper()
	c := prepareCASE(t, newUnsecuredRigOn(t, clk), clk)
	conn := &fakeConn{}
	return &caseOverConn{completedCase: c, conn: conn, route: c.r.b.routeFor(conn), counter: 0x7000}
}

// send dispatches one handshake message of the initiator over the connection.
func (c *caseOverConn) send(t *testing.T, opcode mrp.SCOpcode, payload []byte) {
	t.Helper()
	c.counter++
	hdr := &message.Header{MessageCounter: c.counter, HasSourceNodeID: true, SourceNodeID: completedCaseInitiator}
	proto := message.ProtocolHeader{Initiator: true, Opcode: uint8(opcode), ExchangeID: datatype.ExchangeID(completedCaseExchange), ProtocolID: mrp.SecureChannelProtocolID}
	if err := c.r.b.dispatchSecureChannel(inbound{src: routeOf(c.route), hdr: hdr, proto: proto}, payload); err != nil {
		t.Fatal(err)
	}
}

// last returns the opcode and payload of the last message the bridge wrote
// to the connection.
func (c *caseOverConn) last(t *testing.T) (opcode uint8, payload []byte) {
	t.Helper()
	c.conn.mu.Lock()
	defer c.conn.mu.Unlock()
	if len(c.conn.sent) == 0 {
		t.Fatal("the bridge wrote nothing to the connection")
	}
	msg := c.conn.sent[len(c.conn.sent)-1]
	_, hl, err := message.UnmarshalHeader(msg)
	if err != nil {
		t.Fatal(err)
	}
	proto, _, err := message.UnmarshalProtocolHeader(msg[hl:])
	if err != nil {
		t.Fatal(err)
	}
	return proto.Opcode, msg[hl+protocolHeaderSize(proto):]
}

// holds counts the connection's handshake holds.
func (c *caseOverConn) holds(t *testing.T) int {
	t.Helper()
	r, ok := c.route.(*connRoute)
	if !ok {
		t.Fatalf("route %T", c.route)
	}
	c.r.b.routes.lock()
	defer c.r.b.routes.unlock()
	return len(r.handshakes)
}

// TestCASECompletedRecordEndsWithItsSuccessReport: a CASE handshake a
// Sigma3 completed ends — its record and the provider's adapter — when its
// success report was acknowledged, given up or expired, at once when the
// report went out over TCP, and for a report the retransmission table
// evicted at the bound armed at the send, [unsecuredEntryLifetime], not
// before. The established session stays, and no staked id goes back.
// Acceptance checks 1-4 of the #692 fact note.
func TestCASECompletedRecordEndsWithItsSuccessReport(t *testing.T) {
	t.Parallel()
	t.Run("acknowledged", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			c := completeCASE(t, newFakeClock())
			c.expectHeld(t, "while the success report waits for its acknowledgement")
			route := c.route(t)
			c.acknowledgeReport(t)
			c.expectEnded(t, 0, "at the acknowledgement")
			if got := c.route(t); got != route || c.sessions.Load() != 1 {
				t.Fatalf("the session's route is %s (want %s), %d sessions installed (want 1)", got, route, c.sessions.Load())
			}
		})
	})
	t.Run("given up", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := completeCASEOn(t, clk)
			start := clk.Now()
			for c.r.b.outboundReliable.holdsUnsecuredExchange(caseKey) {
				if clk.Now().Sub(start) >= unsecuredEntryLifetime {
					t.Fatal("the success report was not given up before its lifetime")
				}
				c.expectHeld(t, "while the success report is retransmitted")
				tickStep(c.r.b, clk)
			}
			c.expectEnded(t, 0, "at the give-up")
			if c.sessions.Load() != 1 {
				t.Fatalf("%d sessions installed, want 1", c.sessions.Load())
			}
		})
	})
	t.Run("expired", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := completeCASEOn(t, clk)
			c.r.b.tickOutboundReliable(c.r.b.outboundReliable, clk.Now().Add(unsecuredEntryLifetime))
			c.expectEnded(t, 0, "at the expiry")
		})
	})
	t.Run("over TCP, at the send", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			c := newCASEOverConn(t, newFakeClock())
			c.send(t, mrp.SCOpcodeSigma1, c.sigma1)
			op, sigma2 := c.last(t)
			if mrp.SCOpcode(op) != mrp.SCOpcodeSigma2 {
				t.Fatalf("opcode %#x answered the Sigma1, want Sigma2", op)
			}
			sigma3, err := c.initiator.ProcessSigma2Bytes(sigma2)
			if err != nil {
				t.Fatal(err)
			}
			c.expectHeld(t, "after the Sigma2")
			c.send(t, mrp.SCOpcodeSigma3, sigma3)
			if op, _ := c.last(t); mrp.SCOpcode(op) != mrp.SCOpcodeStatusReport {
				t.Fatalf("opcode %#x answered the Sigma3, want the success report", op)
			}
			c.expectEnded(t, 0, "once the success report was written")
			if c.sessions.Load() != 1 || c.holds(t) != 0 {
				t.Fatalf("%d sessions (want 1), %d connection holds (want 0)", c.sessions.Load(), c.holds(t))
			}
		})
	})
	t.Run("evicted from the table, at its bound", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := completeCASEOn(t, clk)
			sent := clk.Now()
			dropRepliesSilently(c.r.b, caseKey)
			stepTo(clk, sent.Add(unsecuredEntryLifetime-time.Millisecond))
			c.expectHeld(t, "one instant before the bound")
			stepTo(clk, sent.Add(unsecuredEntryLifetime))
			c.expectEnded(t, 0, "at the bound")
		})
	})
}

// TestCASEUnfinishedRecordEndsAtItsDeadline: a CASE handshake whose Sigma3
// never came ends at the responder's wait for it, with no report sent and
// its staked id returned: [Bridge.caseSigma3Wait] from the Sigma2's
// acknowledgement — one instant before it a Sigma3 still completes, after
// it one is acknowledged and reaches no handler — 40 s from the Sigma2 over
// TCP, the connection's hold released, and for a Sigma2 the retransmission
// table evicted the wait after the Sigma2's whole lifetime. Acceptance
// checks 5, 7 and 8 of the #692 fact note.
func TestCASEUnfinishedRecordEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	acked := func(t *testing.T) (*completedCase, *clocktest.Fake, time.Time) {
		t.Helper()
		clk := newFakeClock()
		c := beginCASEOn(t, clk)
		if err := c.controller.send(mrp.StandaloneAckOpcode, datatype.ExchangeID(completedCaseExchange), nil, &c.sigma2Counter); err != nil {
			t.Fatal(err)
		}
		at := clk.Now()
		return c, clk, at
	}
	t.Run("the Sigma2 acknowledged, a Sigma3 one instant before", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			c, clk, at := acked(t)
			stepTo(clk, at.Add(c.r.b.caseSigma3Wait(false)-time.Millisecond))
			c.expectHeld(t, "one instant before the wait ran out")
			if err := c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, nil); err != nil {
				t.Fatal(err)
			}
			c.expectReport(t, c.controller, mrp.GeneralStatusSuccess, "the Sigma3 inside the wait")
			if c.sessions.Load() != 1 {
				t.Fatalf("%d sessions installed, want 1", c.sessions.Load())
			}
		})
	})
	t.Run("the Sigma2 acknowledged, a Sigma3 after", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			c, clk, at := acked(t)
			wait := c.r.b.caseSigma3Wait(false)
			stepTo(clk, at.Add(wait-time.Millisecond))
			c.expectHeld(t, "one instant before the wait ran out")
			stepTo(clk, at.Add(wait))
			c.expectEnded(t, 1, "once the wait ran out")
			if got := c.r.b.outboundReliable.Pending(); got != 0 {
				t.Fatalf("%d replies wait for an acknowledgement at the timeout, want none: no report is sent", got)
			}
			if err := c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, nil); err != nil {
				t.Fatal(err)
			}
			c.expectNoReply(t, 0, "a Sigma3 after the wait")
			if c.sessions.Load() != 0 || c.provider.Active() != 0 {
				t.Fatalf("a Sigma3 after the wait: %d sessions, %d adapters; want none", c.sessions.Load(), c.provider.Active())
			}
		})
	})
	t.Run("over TCP", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := newCASEOverConn(t, clk)
			c.send(t, mrp.SCOpcodeSigma1, c.sigma1)
			at := clk.Now()
			if c.holds(t) != 1 {
				t.Fatalf("%d connection holds after the Sigma1, want 1", c.holds(t))
			}
			stepTo(clk, at.Add(c.r.b.caseSigma3Wait(true)-time.Millisecond))
			c.expectHeld(t, "one instant before the wait ran out")
			stepTo(clk, at.Add(c.r.b.caseSigma3Wait(true)))
			c.expectEnded(t, 1, "once the wait ran out")
			if c.holds(t) != 0 {
				t.Fatalf("%d connection holds after the wait, want 0", c.holds(t))
			}
		})
	})
	t.Run("the Sigma2 evicted from the table", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := beginCASEOn(t, clk)
			sent := clk.Now()
			dropRepliesSilently(c.r.b, caseKey)
			bound := c.r.b.caseSigma3Wait(false) + unsecuredEntryLifetime
			stepTo(clk, sent.Add(bound-time.Millisecond))
			c.expectHeld(t, "one instant before the bound")
			stepTo(clk, sent.Add(bound))
			c.expectEnded(t, 1, "at the bound")
		})
	})
}

// unsecuredEntryInterval is the interval the handshake's reply waits on
// now, false when none is tracked.
func unsecuredEntryInterval(b *Bridge, key HandshakeKey) (time.Duration, bool) {
	tr := b.outboundReliable
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, e := range tr.entriesLocked() {
		if e.exchange.SessionID == 0 && e.exchange.ExchangeID == key.ExchangeID && e.initiator == key.InitiatorNodeID {
			return e.interval, true
		}
	}
	return 0, false
}

// TestCASESigma2GiveUpWaitsTheFinalWait: a Sigma2 whose retransmissions are
// spent does not end its handshake: the record stands for the final wait —
// the Sigma3 wait less the interval the last retransmission waited — and a
// Sigma3 inside it still completes the handshake; at its end the
// handshake ends, no report sent (matter.js MessageExchange.ts:965-992 at
// effbe2151, the #692 fact note's event A). Acceptance check 6.
func TestCASESigma2GiveUpWaitsTheFinalWait(t *testing.T) {
	t.Parallel()
	givenUp := func(t *testing.T) (*completedCase, *clocktest.Fake, time.Time) {
		t.Helper()
		clk := newFakeClock()
		c := beginCASEOn(t, clk)
		var last time.Duration
		start := clk.Now()
		for {
			interval, held := unsecuredEntryInterval(c.r.b, caseKey)
			if !held {
				break
			}
			last = interval
			if clk.Now().Sub(start) >= unsecuredEntryLifetime {
				t.Fatal("the Sigma2 was not given up before its lifetime")
			}
			tickStep(c.r.b, clk)
		}
		if last <= 0 {
			t.Fatal("the Sigma2 was given up without a retransmission")
		}
		c.expectHeld(t, "at the give-up")
		drain(c.controller)
		return c, clk, clk.Now().Add(c.r.b.caseSigma3Wait(false) - last)
	}
	t.Run("a Sigma3 inside the final wait completes", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			c, clk, end := givenUp(t)
			stepTo(clk, end.Add(-time.Millisecond))
			c.expectHeld(t, "one instant before the final wait ran out")
			if err := c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, &c.sigma2Counter); err != nil {
				t.Fatal(err)
			}
			c.expectReport(t, c.controller, mrp.GeneralStatusSuccess, "the Sigma3 inside the final wait")
			if c.sessions.Load() != 1 {
				t.Fatalf("%d sessions installed, want 1", c.sessions.Load())
			}
		})
	})
	t.Run("the handshake ends at its end", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			c, clk, end := givenUp(t)
			stepTo(clk, end.Add(-time.Millisecond))
			c.expectHeld(t, "one instant before the final wait ran out")
			stepTo(clk, end)
			c.expectEnded(t, 1, "once the final wait ran out")
		})
	})
}

// resumeRecordRig is a bridge on a fake clock whose per-exchange provider
// resumes [buildResumeSigma1] into session 0x2001 and lets its adapters go
// through the bridge's eviction hook; a hooked host installs the session
// establishing ([CaseConfig.OnCompletion]).
type resumeRecordRig struct {
	*resumeRig
	provider *PerExchangeCaseProvider
	rec      *completions
	sigma1   []byte
	// counter is the Sigma2_Resume's message counter.
	counter datatype.MessageCounter
}

var resumeKey = HandshakeKey{InitiatorNodeID: 0xD00D, ExchangeID: 0x0400}

func newResumeRecordRig(t *testing.T, hooked bool) *resumeRecordRig {
	t.Helper()
	clk := newFakeClock()
	r := newUnsecuredRigOn(t, clk)
	reg := &fakeSessionRegistry{}
	r.b.AttachSessionRegistry(reg)
	ipk := newCaseTestIPK(t)
	id := newCaseTestIdentity(t, 0xBBBB, 1, ipk)
	sigma1, secret, rid := buildResumeSigma1(t)
	rec := &completions{}
	provider := NewPerExchangeCaseProvider(func() *CaseAdapter {
		responder := sigma.ResponderConfig{
			Identity: id, Verifier: caseTestVerifier{}, SessionID: 0x2001,
			Resumption: &fakeResumptionStore{id: rid, secret: secret},
		}
		a := NewCaseAdapter(CaseConfig{Responder: responder})
		a.setOnEstablished(func(sigma.Established) error { return nil })
		if hooked {
			a.setOnCompletion(rec.hook)
		}
		return a
	})
	provider.SetClock(clk)
	provider.OnEvict(r.b.ForgetSigma1Replied)
	r.b.AttachCaseHandlerProvider(provider)
	rr := &resumeRecordRig{
		resumeRig: &resumeRig{r: r, clk: clk, reg: reg, p: newPipelinePeer(t, r.b, r.net, 0xD00D)},
		provider:  provider, rec: rec, sigma1: sigma1,
	}
	if err := rr.p.send(mrp.SCOpcodeSigma1, resumeKey.ExchangeID, sigma1, nil); err != nil {
		t.Fatal(err)
	}
	_, rr.counter, _ = rr.p.recv(mrp.SCOpcodeSigma2Resume, "Sigma2_Resume")
	if !rr.r.b.handshakeCompleted(resumeKey) {
		t.Fatal("the resumption is not recorded as completed")
	}
	return rr
}

// expectStands fails t unless the resumption's record and adapter stand.
func (rr *resumeRecordRig) expectStands(t *testing.T, when string) {
	t.Helper()
	if !rr.r.b.sigma1RecordHeld(resumeKey) || rr.provider.Active() != 1 {
		t.Fatalf("%s: record held %v, %d adapters; want both", when, rr.r.b.sigma1RecordHeld(resumeKey), rr.provider.Active())
	}
}

// expectEnded fails t unless the resumption's record and adapter are gone
// and the host was told completions want, the session closed by no id.
func (rr *resumeRecordRig) expectEnded(t *testing.T, want []completion, when string) {
	t.Helper()
	if rr.r.b.sigma1RecordHeld(resumeKey) || rr.provider.Active() != 0 {
		t.Fatalf("%s: record held %v, %d adapters; want neither", when, rr.r.b.sigma1RecordHeld(resumeKey), rr.provider.Active())
	}
	got := rr.rec.snapshot()
	if len(got) != len(want) {
		t.Fatalf("%s: completions %+v, want %+v", when, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: completions %+v, want %+v", when, got, want)
		}
	}
	if closed := rr.closed(); len(closed) != 0 {
		t.Fatalf("%s: closed %v by id", when, closed)
	}
}

// TestCASEResumedRecordEndsWithItsWait: the record of a resumption — and the
// provider's adapter — stand through the session's wait for the initiator's
// Success and end with it: at the peer's Success (the session established),
// at a failure report, at the wait's deadline, at the Sigma2_Resume's
// give-up and at another message (the session closed in each of those
// four); for a host that installs established, with no wait, at the
// Sigma2_Resume's acknowledgement. Ending never closes an established
// session. Acceptance check 9 of the #692 fact note.
func TestCASEResumedRecordEndsWithItsWait(t *testing.T) {
	t.Parallel()
	established := []completion{{sessionID: 0x2001, completed: true}}
	failed := []completion{{sessionID: 0x2001, completed: false}}
	report := secureChannelReport
	t.Run("the peer's Success", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rr := newResumeRecordRig(t, true)
			rr.expectStands(t, "while the session waits")
			if err := rr.p.send(mrp.SCOpcodeStatusReport, resumeKey.ExchangeID, report(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess), &rr.counter); err != nil {
				t.Fatal(err)
			}
			rr.expectEnded(t, established, "at the Success")
			stepTo(rr.clk, rr.clk.Now().Add(rr.r.b.CaseHandshakeLifetime()))
			rr.expectEnded(t, established, "long after the Success")
		})
	})
	t.Run("a failure report", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rr := newResumeRecordRig(t, true)
			if err := rr.p.send(mrp.SCOpcodeStatusReport, resumeKey.ExchangeID, report(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam), &rr.counter); err != nil {
				t.Fatal(err)
			}
			rr.expectEnded(t, failed, "at the failure report")
		})
	})
	t.Run("the deadline", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rr := newResumeRecordRig(t, true)
			if err := rr.p.send(mrp.StandaloneAckOpcode, resumeKey.ExchangeID, nil, &rr.counter); err != nil {
				t.Fatal(err)
			}
			at := rr.clk.Now()
			wait := rr.r.b.caseSigma3Wait(false)
			stepTo(rr.clk, at.Add(wait-time.Millisecond))
			rr.expectStands(t, "one instant before the deadline")
			stepTo(rr.clk, at.Add(wait))
			rr.expectEnded(t, failed, "at the deadline")
		})
	})
	t.Run("the Sigma2_Resume's give-up", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rr := newResumeRecordRig(t, true)
			start := rr.clk.Now()
			for rr.r.b.outboundReliable.holdsUnsecuredExchange(resumeKey) {
				if rr.clk.Now().Sub(start) >= unsecuredEntryLifetime {
					t.Fatal("the Sigma2_Resume was not given up before its lifetime")
				}
				rr.expectStands(t, "while the Sigma2_Resume is retransmitted")
				tickStep(rr.r.b, rr.clk)
			}
			rr.expectEnded(t, failed, "at the give-up")
		})
	})
	t.Run("another message", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rr := newResumeRecordRig(t, true)
			if err := rr.p.send(mrp.SCOpcodeSigma3, resumeKey.ExchangeID, []byte{0x15, 0x18}, &rr.counter); err != nil {
				t.Fatal(err)
			}
			rr.expectEnded(t, failed, "at another message")
		})
	})
	t.Run("a host that installs established", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rr := newResumeRecordRig(t, false)
			rr.expectStands(t, "while the Sigma2_Resume waits for its acknowledgement")
			if err := rr.p.send(mrp.StandaloneAckOpcode, resumeKey.ExchangeID, nil, &rr.counter); err != nil {
				t.Fatal(err)
			}
			rr.expectEnded(t, nil, "at the Sigma2_Resume's acknowledgement")
		})
	})
}

// TestCASESigma1AgainAfterTheEndBeginsAfresh: once a handshake ended by its
// own events — completed and its success report acknowledged, or in
// progress and its Sigma3 wait run out — the same Sigma1 again meets a
// fresh adapter: a fresh Sigma2, not the old bytes, and one new record, as
// matter.js begins a fresh run once the last one ended
// (packages/protocol/src/protocol/ExchangeManager.ts:311-326 at effbe2151).
// Acceptance check 10 of the #692 fact note.
func TestCASESigma1AgainAfterTheEndBeginsAfresh(t *testing.T) {
	t.Parallel()
	again := func(t *testing.T, c *completedCase) {
		t.Helper()
		c.expectEnded(t, c.released.Load(), "before the Sigma1 again")
		if err := c.controller.send(mrp.SCOpcodeSigma1, datatype.ExchangeID(completedCaseExchange), c.sigma1, nil); err != nil {
			t.Fatal(err)
		}
		sigma2, _, _ := c.controller.recv(mrp.SCOpcodeSigma2, "the same Sigma1 again")
		if bytes.Equal(sigma2, c.sigma2) {
			t.Fatal("the same Sigma1 again was answered with the ended handshake's Sigma2")
		}
		if records, _, _ := handshakeState(c.r.b); records != 1 || c.provider.Active() != 1 {
			t.Fatalf("%d records, %d adapters after the Sigma1 again; want one each", records, c.provider.Active())
		}
	}
	t.Run("after the success report's acknowledgement", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			c := completeCASE(t, newFakeClock())
			c.acknowledgeReport(t)
			again(t, c)
		})
	})
	t.Run("after the Sigma3 wait", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := beginCASEOn(t, clk)
			if err := c.controller.send(mrp.StandaloneAckOpcode, datatype.ExchangeID(completedCaseExchange), nil, &c.sigma2Counter); err != nil {
				t.Fatal(err)
			}
			stepTo(clk, clk.Now().Add(c.r.b.caseSigma3Wait(false)))
			again(t, c)
		})
	})
}

// TestCASEReplacedRecordsDeadlineEndsNothing: a record a Sigma1 over it
// replaced stops its deadline, and that deadline's expiry ends nothing of
// the record that replaced it — the expiry names the record by its seq.
// Acceptance check 11 of the #692 fact note.
func TestCASEReplacedRecordsDeadlineEndsNothing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		clk := newFakeClock()
		c := beginCASEOn(t, clk)
		c.r.b.mu.RLock()
		old, _ := c.r.b.sc.recordOf(caseKey)
		c.r.b.mu.RUnlock()
		if old.deadline == nil || old.adapter == nil {
			t.Fatalf("the begun record has deadline %v and adapter %v, want both", old.deadline, old.adapter)
		}
		c.r.b.sigma1BeganHandshake(caseKey, sha256.Sum256([]byte("another Sigma1")), true, old.adapter, false, nil)
		if old.deadline.Stop() {
			t.Fatal("the replaced record's deadline was still armed")
		}
		c.r.b.sigma1DeadlineExpired(caseKey, old.seq)
		c.expectHeld(t, "after the replaced record's deadline")
		if recordDeadline(c.r.b, caseKey) == nil {
			t.Fatal("the replacing record has no deadline")
		}
	})
}

// TestCASERecordEndsLeaveNoTimer: every other end of a record — the
// provider's Forget, Reset and reaper, the bound on records, the abort of a
// fabric's handshakes and Stop — stops the record's deadline with it.
// Acceptance check 12 of the #692 fact note.
func TestCASERecordEndsLeaveNoTimer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, c *completedCase, clk *clocktest.Fake)
	}{
		{"Forget", func(_ *testing.T, c *completedCase, _ *clocktest.Fake) { c.provider.Forget(caseKey) }},
		{"Reset", func(_ *testing.T, c *completedCase, _ *clocktest.Fake) { c.provider.Reset() }},
		{"the reaper", func(_ *testing.T, c *completedCase, clk *clocktest.Fake) {
			clk.Advance(time.Second)
			c.provider.reap(time.Millisecond)
		}},
		{"the bound on records", func(_ *testing.T, c *completedCase, _ *clocktest.Fake) {
			var last HandshakeKey
			for i := range maxCaseHandshakes {
				last = HandshakeKey{InitiatorNodeID: datatype.NodeID(0x9000 + uint64(i)), ExchangeID: 0x0300}
				h := sha256.Sum256([]byte{byte(i), byte(i >> 8)})
				c.r.b.markSigma1Replied(last, h)
				c.r.b.sigma1BeganHandshake(last, h, false, nil, false, nil)
			}
			c.r.b.boundSigma1Records(last)
		}},
		{"the abort of the fabric's handshakes", func(t *testing.T, c *completedCase, _ *clocktest.Fake) {
			t.Helper()
			if n := c.r.b.abortFabricHandshakes(datatype.FabricIndex(completedCaseFabricIndex)); n != 1 {
				t.Fatalf("aborted %d handshakes, want 1", n)
			}
		}},
		{"Stop", func(t *testing.T, c *completedCase, _ *clocktest.Fake) {
			t.Helper()
			if err := c.r.b.Stop(t.Context()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				clk := newFakeClock()
				c := beginCASEOn(t, clk)
				deadline := recordDeadline(c.r.b, caseKey)
				if deadline == nil {
					t.Fatal("the begun record has no deadline")
				}
				tc.end(t, c, clk)
				if c.recordHeld() {
					t.Fatal("the record outlived its end")
				}
				if deadline.Stop() {
					t.Fatal("the ended record's deadline was still armed")
				}
			})
		})
	}
}

// TestCASESharedHandlerEndEndsOneKey: through a custom provider that returns
// one adapter for every key, the end of one key's handshake ends that key's
// record only: the shared adapter is not ended and returns no id, and the
// other key's record stands. Acceptance check 13 of the #692 fact note.
func TestCASESharedHandlerEndEndsOneKey(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		clk := newFakeClock()
		c := beginCASEOn(t, clk)
		shared, ok := c.provider.Resolve(caseKey).(*CaseAdapter)
		if !ok {
			t.Fatal("no adapter for the handshake")
		}
		c.r.b.attachSharedCaseHandler(shared)
		other := HandshakeKey{InitiatorNodeID: 0x7777, ExchangeID: 0x0303}
		h := sha256.Sum256([]byte("the other key's Sigma1"))
		c.r.b.markSigma1Replied(other, h)
		c.r.b.sigma1BeganHandshake(other, h, false, shared, false, nil)
		if err := c.controller.send(mrp.StandaloneAckOpcode, datatype.ExchangeID(completedCaseExchange), nil, &c.sigma2Counter); err != nil {
			t.Fatal(err)
		}
		shared.place = nil
		stepTo(clk, clk.Now().Add(c.r.b.caseSigma3Wait(false)))
		if c.recordHeld() {
			t.Fatal("the key's record outlived its Sigma3 wait")
		}
		if !c.r.b.sigma1RecordHeld(other) {
			t.Fatal("the end of one key ended the other key's record")
		}
		if shared.handshakeEnded() || c.released.Load() != 0 {
			t.Fatalf("the shared adapter ended %v, %d ids returned; want neither", shared.handshakeEnded(), c.released.Load())
		}
	})
}

// TestCASECompletedRecordRechecksATrackedReply: a completed record whose
// deadline finds its success report still waiting for an acknowledgement
// looks again shortly after, so a report the retransmission table loses
// without a give-up — which tells nothing — ends the record then, not at
// the provider's reaper.
func TestCASECompletedRecordRechecksATrackedReply(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		clk := newFakeClock()
		c := completeCASEOn(t, clk)
		completed := clk.Now()
		stepTo(clk, completed.Add(unsecuredEntryLifetime))
		c.expectHeld(t, "at the deadline, the report still tracked")
		dropRepliesSilently(c.r.b, caseKey)
		stepTo(clk, clk.Now().Add(sigma1RecordRecheck))
		c.expectEnded(t, 0, "one recheck after the report was lost")
	})
}

// TestCASERecordEndRaces: the events that end a record race each other and
// the handshake's own messages without a data race, and none leaves a
// session established under a returned id (R2 of the #692 fact note) or a
// record without its end (R1). Run under -race. Acceptance check 14.
func TestCASERecordEndRaces(t *testing.T) {
	t.Parallel()
	t.Run("acknowledgement, give-up and deadline on one record", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := beginCASEOn(t, clk)
			c.r.b.mu.RLock()
			seq := c.r.b.sc.recordAt(caseKey).seq
			c.r.b.mu.RUnlock()
			var wg sync.WaitGroup
			wg.Go(func() { c.r.b.unsecuredReplyAcknowledged(caseKey) })
			wg.Go(func() { c.r.b.unsecuredReplyGivenUp(caseKey, time.Second) })
			wg.Go(func() { c.r.b.sigma1DeadlineExpired(caseKey, seq) })
			wg.Wait()
			stepTo(clk, clk.Now().Add(c.r.b.CaseHandshakeLifetime()))
			c.expectEnded(t, 1, "after the races and the lifetime")
		})
	})
	t.Run("deadline and a Sigma3 in dispatch", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := beginCASEOn(t, clk)
			if err := c.controller.send(mrp.StandaloneAckOpcode, datatype.ExchangeID(completedCaseExchange), nil, &c.sigma2Counter); err != nil {
				t.Fatal(err)
			}
			c.r.b.mu.RLock()
			seq := c.r.b.sc.recordAt(caseKey).seq
			c.r.b.mu.RUnlock()
			var wg sync.WaitGroup
			wg.Go(func() {
				_ = c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, nil)
			})
			wg.Go(func() { c.r.b.sigma1DeadlineExpired(caseKey, seq) })
			wg.Wait()
			if c.sessions.Load() == 1 && c.released.Load() == 1 {
				t.Fatal("a session was established under the id the handshake returned")
			}
			if c.sessions.Load()+c.released.Load() != 1 {
				t.Fatalf("%d sessions, %d ids returned; want one of the two", c.sessions.Load(), c.released.Load())
			}
		})
	})
	t.Run("the end and a Sigma1 on the same key", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := completeCASEOn(t, clk)
			if err := c.controller.send(mrp.StandaloneAckOpcode, datatype.ExchangeID(completedCaseExchange), nil, &c.report); err != nil {
				t.Fatal(err)
			}
			// The ack ended the record; take a fresh one on the key and race
			// its end against another Sigma1.
			if err := c.controller.send(mrp.SCOpcodeSigma1, datatype.ExchangeID(completedCaseExchange), c.sigma1, nil); err != nil {
				t.Fatal(err)
			}
			c.r.b.mu.RLock()
			rec, _ := c.r.b.sc.recordOf(caseKey)
			c.r.b.mu.RUnlock()
			var wg sync.WaitGroup
			wg.Go(func() { c.r.b.endSigma1Record(caseKey, rec) })
			wg.Go(func() {
				_ = c.controller.send(mrp.SCOpcodeSigma1, datatype.ExchangeID(completedCaseExchange), append([]byte(nil), c.sigma1...), nil)
			})
			wg.Wait()
			stepTo(clk, clk.Now().Add(c.r.b.CaseHandshakeLifetime()+time.Second))
			if records, _, _ := handshakeState(c.r.b); records != 0 || c.provider.Active() != 0 {
				t.Fatalf("%d records, %d adapters after the lifetime; want none", records, c.provider.Active())
			}
		})
	})
	t.Run("the end's provider exit and a fresh adapter's record", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := beginCASEOn(t, clk)
			var evictions atomic.Int32
			c.provider.OnEvict(func(k HandshakeKey) {
				evictions.Add(1)
				c.r.b.ForgetSigma1Replied(k)
			})
			c.r.b.mu.RLock()
			rec, _ := c.r.b.sc.recordOf(caseKey)
			c.r.b.mu.RUnlock()
			if !c.r.b.endSigma1Record(caseKey, rec) {
				t.Fatal("the record did not end")
			}
			if evictions.Load() != 0 || c.provider.Active() != 0 {
				t.Fatalf("%d evictions, %d adapters after the router's end; want none: the end runs no by-key forget", evictions.Load(), c.provider.Active())
			}
			// A fresh adapter of the key begins a handshake; an eviction of
			// the ended adapter that lands only now — a by-key forget — ends
			// none of it.
			if err := c.controller.send(mrp.SCOpcodeSigma1, datatype.ExchangeID(completedCaseExchange), c.sigma1, nil); err != nil {
				t.Fatal(err)
			}
			if !c.recordHeld() || c.provider.Active() != 1 {
				t.Fatalf("record held %v, %d adapters; want the fresh handshake's", c.recordHeld(), c.provider.Active())
			}
			c.r.b.ForgetSigma1Replied(caseKey)
			if !c.recordHeld() || !c.r.b.outboundReliable.holdsUnsecuredExchange(caseKey) || c.provider.Active() != 1 {
				t.Fatalf("after a late forget: record held %v, Sigma2 tracked %v, %d adapters; want the fresh handshake untouched",
					c.recordHeld(), c.r.b.outboundReliable.holdsUnsecuredExchange(caseKey), c.provider.Active())
			}
		})
	})
	t.Run("a forget that reaches a fresh adapter's Sigma1 being judged", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := beginCASEOn(t, clk)
			c.r.b.mu.RLock()
			rec, _ := c.r.b.sc.recordOf(caseKey)
			c.r.b.mu.RUnlock()
			c.r.b.endSigma1Record(caseKey, rec)
			// The fresh adapter's Sigma1 is judged — its record made, with
			// no adapter yet — as the by-key forget of an eviction lands.
			var fresh *CaseAdapter
			orig := c.provider.factory
			c.provider.factory = func() *CaseAdapter {
				a := orig()
				fresh = a
				cfg := a.cfg.Responder
				cfg.Resolver = hookedResolver{inner: c.resolver, before: func() { c.r.b.ForgetSigma1Replied(caseKey) }}
				a.responder = sigma.NewResponder(cfg)
				return a
			}
			before := c.released.Load()
			if err := c.controller.send(mrp.SCOpcodeSigma1, datatype.ExchangeID(completedCaseExchange), c.sigma1, nil); err != nil {
				t.Fatal(err)
			}
			if fresh == nil {
				t.Fatal("no fresh adapter judged the Sigma1")
			}
			if c.recordHeld() || c.provider.Active() != 0 || !fresh.handshakeEnded() {
				t.Fatalf("record held %v, %d adapters, fresh adapter ended %v; want the unrecorded handshake ended", c.recordHeld(), c.provider.Active(), fresh.handshakeEnded())
			}
			if c.released.Load() != before+1 || c.r.b.outboundReliable.holdsUnsecuredExchange(caseKey) {
				t.Fatalf("%d ids returned, Sigma2 tracked %v; want its id returned and its Sigma2 dropped", c.released.Load()-before, c.r.b.outboundReliable.holdsUnsecuredExchange(caseKey))
			}
		})
	})
	t.Run("the end during a Sigma1's responder step", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			c := beginCASEOn(t, newFakeClock())
			a, ok := c.provider.Resolve(caseKey).(*CaseAdapter)
			if !ok {
				t.Fatal("no adapter for the handshake")
			}
			a.mu.RLock()
			lastSigma2 := a.lastSigma2
			a.mu.RUnlock()
			var released []uint16
			a.setOnUnfinished(func(id datatype.SessionID) { released = append(released, uint16(id)) })
			const renewed = 0x2222
			// The renewer runs inside the responder's step, after
			// processSigma1's first check of the end; the router's end
			// lands there: its critical section marks the adapter ended
			// ([CaseAdapter.endHandshake], which returned the id held
			// before the step).
			cfg := a.cfg.Responder
			cfg.SessionID = 0
			cfg.RenewSessionID = func(datatype.SessionID) (datatype.SessionID, bool) {
				a.mu.Lock()
				a.stage, a.staked = caseEnded, 0
				a.mu.Unlock()
				return renewed, true
			}
			a.responder = sigma.NewResponder(cfg)
			another, err := sigma.NewPeerInitiator(c.initiatorConfig)
			if err != nil {
				t.Fatal(err)
			}
			s1, err := another.GenerateSigma1()
			if err != nil {
				t.Fatal(err)
			}
			res, err := a.step(caseAwaitSigma1, s1)
			if err != nil || res.began(err) {
				t.Fatalf("Sigma1 ended during its step: opcode %#x, err %v; want a refusal", res.reply.Opcode, err)
			}
			a.mu.RLock()
			same := bytes.Equal(a.lastSigma2, lastSigma2)
			a.mu.RUnlock()
			if !same || len(released) != 1 || released[0] != renewed || c.sessions.Load() != 0 {
				t.Fatalf("Sigma2 kept %v, ids returned %v, %d sessions; want the old Sigma2, [%#x], none", same, released, c.sessions.Load(), renewed)
			}
		})
	})
	t.Run("the provider's reaper and an event end", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := newFakeClock()
			c := beginCASEOn(t, clk)
			clk.Advance(time.Second)
			c.r.b.mu.RLock()
			seq := c.r.b.sc.recordAt(caseKey).seq
			c.r.b.mu.RUnlock()
			var wg sync.WaitGroup
			wg.Go(func() { c.provider.reap(time.Millisecond) })
			wg.Go(func() { c.r.b.sigma1DeadlineExpired(caseKey, seq) })
			wg.Wait()
			c.expectEnded(t, 1, "after the reaper and the deadline")
		})
	})
}

// TestCASEHandshakeLifetimeBoundsTheLongestPath: the longest path the
// handshake's own events allow — a Sigma2 the table evicted, its Sigma3 at
// the last instant of the wait after it, and a success report the table
// evicted too — ends within [Bridge.CaseHandshakeLifetime] of the Sigma1,
// the bound node's reaper TTL is set above (owner decision D2).
func TestCASEHandshakeLifetimeBoundsTheLongestPath(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		clk := newFakeClock()
		c := beginCASEOn(t, clk)
		began := clk.Now()
		life := c.r.b.CaseHandshakeLifetime()
		dropRepliesSilently(c.r.b, caseKey)
		stepTo(clk, began.Add(c.r.b.caseSigma3Wait(false)+unsecuredEntryLifetime-time.Millisecond))
		if err := c.controller.send(mrp.SCOpcodeSigma3, datatype.ExchangeID(completedCaseExchange), c.sigma3, &c.sigma2Counter); err != nil {
			t.Fatal(err)
		}
		c.expectReport(t, c.controller, mrp.GeneralStatusSuccess, "the Sigma3 at the wait's last instant")
		dropRepliesSilently(c.r.b, caseKey)
		stepTo(clk, began.Add(life-2*time.Millisecond))
		c.expectHeld(t, "before the lifetime")
		stepTo(clk, began.Add(life))
		c.expectEnded(t, 0, "at the lifetime")
	})
}

// TestCASEEndedAdapterBeginsAndEstablishesNothing: a Sigma1 or Sigma3 that
// reaches an adapter after the router ended its handshake — one that was in
// dispatch as the end ran — begins and establishes nothing: the Sigma1 is
// refused, the Sigma3 changes nothing and is not answered, and no session is
// installed under the id the end returned (R2 of the #692 fact note).
func TestCASEEndedAdapterBeginsAndEstablishesNothing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		c := beginCASEOn(t, newFakeClock())
		a, ok := c.provider.Resolve(caseKey).(*CaseAdapter)
		if !ok {
			t.Fatal("no adapter for the handshake")
		}
		a.endHandshake(false)
		if !a.handshakeEnded() || c.released.Load() != 1 || c.provider.Active() != 0 {
			t.Fatalf("ended %v, %d ids returned, %d adapters; want ended, 1, 0", a.handshakeEnded(), c.released.Load(), c.provider.Active())
		}
		res, err := a.step(caseAwaitSigma3, c.sigma3)
		if err != nil || res.reply.Opcode != 0 || res.reply.Payload != nil || res.outcome != stepOfEnded {
			t.Fatalf("Sigma3 on the ended adapter: %+v, err %v; want nothing, stepOfEnded", res, err)
		}
		res, err = a.step(caseAwaitSigma1, c.sigma1)
		if err != nil || res.began(err) {
			t.Fatalf("Sigma1 on the ended adapter: opcode %#x, err %v; want a refusal", res.reply.Opcode, err)
		}
		if c.sessions.Load() != 0 || c.released.Load() != 1 {
			t.Fatalf("%d sessions, %d ids returned; want 0, 1", c.sessions.Load(), c.released.Load())
		}
	})
}

// hookedResolver is inner with before run as a Sigma1's destination is
// resolved: inside the responder's step, while the router judges the
// Sigma1.
type hookedResolver struct {
	inner  oneFabricResolver
	before func()
}

func (r hookedResolver) ResolveSigma1Destination(destinationID [32]byte, initiatorRandom [sigma.RandomSize]byte) (*sigma.Identity, sigma.PeerVerifier, bool) {
	r.before()
	return r.inner.ResolveSigma1Destination(destinationID, initiatorRandom)
}

func (r hookedResolver) ResolveFabricIndex(index datatype.FabricIndex) (*sigma.Identity, sigma.PeerVerifier, bool) {
	return r.inner.ResolveFabricIndex(index)
}

func (r hookedResolver) CommitResolution() { r.inner.CommitResolution() }
