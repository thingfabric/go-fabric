// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package exchange

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// oneMRPSpan returns the single matter.mrp.send span rec holds.
func oneMRPSpan(t *testing.T, rec *tracetest.Recorder) tracetest.Record {
	t.Helper()
	spans := rec.Named(contract.SpanMRPSend)
	if len(spans) != 1 {
		t.Fatalf("%d matter.mrp.send spans, want 1 (all %+v)", len(spans), rec.Spans())
	}
	if spans[0].Kind != contract.SpanClient {
		t.Errorf("kind %v, want client", spans[0].Kind)
	}
	return spans[0]
}

// TestMRPSendSpanRetransmitThenAck: a reliable send retransmitted once
// and then acknowledged is one matter.mrp.send span, a child of the
// caller's, with one retransmit event, one retransmission, the message
// counter and the exchange's ids, and no failure.
func TestMRPSendSpanRetransmitThenAck(t *testing.T) {
	t.Parallel()
	rec := tracetest.New(t)
	m, conn, clock := newTestManager(t, Config{Version: versiontest.Profile(), Tracer: rec})
	s, p := newSecurePair(t, m, 0x0311, false)
	x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	parent, _ := rec.StartSpan(context.Background(), contract.SpanIMRead, contract.SpanStart{Kind: contract.SpanClient})
	done := make(chan error, 1)
	go func() { done <- x.Send(parent, im.OpcodeReadRequest, nil, SendOptions{}) }()
	first := p.decode(t, conn.nextOn(t, x).bytes)
	iv, active := s.timing()
	clock.Advance(RetransmissionInterval(0, iv, active, 0.5, Pad{}))
	conn.next(t)
	p.send(t, s.ID(), ackFor(x.ID(), first.hdr.MessageCounter), nil)
	if err := waitErr(t, done); err != nil {
		t.Fatal(err)
	}
	sp := oneMRPSpan(t, rec)
	if sp.Parent != 1 {
		t.Errorf("parent %d, want the caller's span 1", sp.Parent)
	}
	if sp.Err != nil || !sp.Ended {
		t.Errorf("err %v ended %v, want no failure and ended", sp.Err, sp.Ended)
	}
	if len(sp.Events) != 1 || sp.Events[0].Name != contract.SpanEventRetransmit || sp.Events[0].Attrs[contract.TraceRetransmissions].Int64() != 1 {
		t.Errorf("events %+v, want one retransmit with retransmissions 1", sp.Events)
	}
	want := map[string]int64{
		contract.TraceRetransmissions: 1,
		contract.TraceSessionID:       int64(s.ID()),
		contract.TraceExchangeID:      int64(x.ID()),
	}
	for k, v := range want {
		if got := sp.Attrs[k].Int64(); got != v {
			t.Errorf("%s = %d, want %d", k, got, v)
		}
	}
	if got := sp.Attrs[contract.TraceMessageCounter].Uint64(); got != uint64(first.hdr.MessageCounter) {
		t.Errorf("message_counter %d, want %d", got, first.hdr.MessageCounter)
	}
	// Only the caller's own span stays open.
	if open := rec.Open(); len(open) != 1 || open[0].ID != 1 {
		t.Errorf("open spans %+v, want only the caller's", open)
	}
}

// TestMRPSendSpanGiveUp: a reliable send the peer never acknowledges
// within the MRP budget fails its span with the send's
// PeerUnresponsiveError, a retransmit event per retransmission.
func TestMRPSendSpanGiveUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rec := tracetest.New(t)
		m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile(), Tracer: rec})
		s, _ := newUnsecured(t, m)
		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done := sendAsync(x, 0x20, []byte{1}, SendOptions{})
		conn.nextOn(t, x)
		// The idle schedule of TestRetransmissionSchedule, then its final wait.
		for _, b := range []time.Duration{618, 618, 990, 1584} {
			clk.Advance(b * time.Millisecond)
			conn.next(t)
		}
		clk.Advance(2534 * time.Millisecond)
		clk.Advance(11229*time.Millisecond - 2534*time.Millisecond)
		err := waitErr(t, done)
		var unresponsive *PeerUnresponsiveError
		if !errors.As(err, &unresponsive) {
			t.Fatalf("Send = %v, want PeerUnresponsiveError", err)
		}
		sp := oneMRPSpan(t, rec)
		if !errors.As(sp.Err, &unresponsive) {
			t.Errorf("span failure %v, want the send's PeerUnresponsiveError", sp.Err)
		}
		if got := sp.Attrs[contract.TraceRetransmissions].Int64(); got != MaxTransmissions-1 {
			t.Errorf("retransmissions %d, want %d", got, MaxTransmissions-1)
		}
		if len(sp.Events) != MaxTransmissions-1 {
			t.Errorf("%d retransmit events, want %d", len(sp.Events), MaxTransmissions-1)
		}
		rec.RequireEnded(t)
	})
}

// TestMRPSendSpanOnlyReliable: a send without an acknowledgement —
// SuppressAck or DisableMRP — begins no span; a send on a closed
// exchange begins one and fails it with the send's error.
func TestMRPSendSpanOnlyReliable(t *testing.T) {
	t.Parallel()
	rec := tracetest.New(t)
	m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile(), Tracer: rec})
	s, _ := newSecurePair(t, m, 0x0312, false)
	x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	for _, opts := range []SendOptions{{SuppressAck: true}, {DisableMRP: true}} {
		if err := x.Send(context.Background(), im.OpcodeStatusResponse, nil, opts); err != nil {
			t.Fatal(err)
		}
		conn.next(t)
	}
	if spans := rec.Spans(); len(spans) != 0 {
		t.Fatalf("unreliable sends began spans %+v", spans)
	}
	x.Close()
	err := x.Send(context.Background(), im.OpcodeReadRequest, nil, SendOptions{})
	if !errors.Is(err, ErrExchangeClosed) {
		t.Fatalf("Send on a closed exchange = %v", err)
	}
	if sp := oneMRPSpan(t, rec); !errors.Is(sp.Err, ErrExchangeClosed) {
		t.Errorf("span failure %v, want ErrExchangeClosed", sp.Err)
	}
	rec.RequireEnded(t)
}

// TestMRPSendSpanHostileTracer (rule T2): a tracer that hands back a
// cancelled context does not cancel the send.
func TestMRPSendSpanHostileTracer(t *testing.T) {
	t.Parallel()
	rec := tracetest.New(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	rec.Return = func(context.Context, context.Context) context.Context { return cancelled }
	m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile(), Tracer: rec})
	s, p := newSecurePair(t, m, 0x0313, false)
	x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	done := sendAsync(x, im.OpcodeReadRequest, nil, SendOptions{})
	first := p.decode(t, conn.nextOn(t, x).bytes)
	p.send(t, s.ID(), ackFor(x.ID(), first.hdr.MessageCounter), nil)
	if err := waitErr(t, done); err != nil {
		t.Fatalf("Send under a hostile tracer = %v", err)
	}
	rec.RequireEnded(t)
}

// discardConn drops every datagram.
type discardConn struct{}

func (discardConn) Send(*net.UDPAddr, []byte) error { return nil }

// sendRoundAllocs is the allocations of one reliable send on a fresh
// exchange of m answered by the peer's standalone ack, the ack delivered
// from OnTransmitted so the round runs on one goroutine.
func sendRoundAllocs(t *testing.T, m *Manager) float64 {
	t.Helper()
	s, p := newSecurePair(t, m, 0x0401, false)
	x, err := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	payload := []byte{1, 2, 3}
	var opts SendOptions
	opts.OnTransmitted = func() {
		x.mu.Lock()
		counter := x.sentToAck.counter
		x.mu.Unlock()
		p.send(t, s.ID(), ackFor(x.ID(), counter), nil)
	}
	round := func() {
		if err := x.Send(ctx, im.OpcodeReadRequest, payload, opts); err != nil {
			t.Fatal(err)
		}
	}
	round()
	return testing.AllocsPerRun(200, round)
}

// sendRoundAllocsBefore is sendRoundAllocs measured at e70ff625c, before
// Send began spans: the round's own allocations — the seal, the peer's
// ack, the receive path. A change of the send path that moves it updates
// it in the same commit: two fewer since Encrypt returns the ciphertext
// itself.
const sendRoundAllocsBefore = 43

// TestSendOffPathAllocs (rule T5): without a tracer a reliable send
// allocates exactly what it did before the span was added — an equality
// ratchet, so a later saving lowers sendRoundAllocsBefore.
func TestSendOffPathAllocs(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}
	m, err := NewManager(discardConn{}, Config{Version: versiontest.Profile(), Clock: newFakeClock(), Rand: func() float64 { return 0.5 }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	if n := sendRoundAllocs(t, m); n != sendRoundAllocsBefore {
		t.Errorf("reliable send without a tracer: %v allocations per round, want %d — a saving lowers sendRoundAllocsBefore in the same commit", n, sendRoundAllocsBefore)
	}
}
