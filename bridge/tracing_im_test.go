// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/cryptotest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// spanServer serves OnOff on the root and records the span the context of
// each write and invoke carries, as a host's handler sees it (rule T3).
type spanServer struct {
	mu      sync.Mutex
	val     uint16
	written []int
	invoked []int
}

func (s *spanServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.val, true
}

func (s *spanServer) MatterWrite(ctx context.Context, a datatype.AttributeID, v any) ([]datatype.AttributeID, error) {
	id, _ := tracetest.SpanFromContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written = append(s.written, id)
	if u, ok := v.(uint16); ok {
		s.val = u
	}
	return []datatype.AttributeID{a}, nil
}

func (s *spanServer) MatterInvoke(ctx context.Context, _ datatype.CommandID, _ any) (any, error) {
	id, _ := tracetest.SpanFromContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invoked = append(s.invoked, id)
	return nil, nil
}

func (s *spanServer) MatterDescribe() contract.ClusterDescription {
	return paritytest.Describe(0x0006)
}

func (s *spanServer) spans() (written, invoked []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.written...), append([]int(nil), s.invoked...)
}

// traceRun is a started bridge serving a spanServer to one PASE peer
// whose every IM message the bridge sends is collected raw, as it was on
// the wire: the priming and flushed reports are answered Success.
type traceRun struct {
	t    *testing.T
	b    *Bridge
	srv  *spanServer
	mgr  *subscription.Manager
	conn deadlineConn
	got  chan []byte
	// silent leaves every ReportData unanswered from when it is set.
	silent atomic.Bool
}

func newTraceRun(t *testing.T, tracer contract.Tracer) *traceRun {
	t.Helper()
	b, nw := newStartedBridgeNet(t)
	if tracer != nil {
		b.AttachTracer(tracer)
	}
	srv := &spanServer{}
	mustAttachRoot(t, b, []contract.ClusterServer{srv})
	mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
	if err := b.AttachSubscriptionManager(mgr); err != nil {
		t.Fatal(err)
	}
	attachPASETestPeer(t, b)
	r := &traceRun{t: t, b: b, srv: srv, mgr: mgr, conn: memPeer(t, nw), got: make(chan []byte, 32)}
	go r.read()
	return r
}

// read collects every IM message the bridge sends, raw, and answers a
// ReportData that waits for the peer.
func (r *traceRun) read() {
	defer close(r.got)
	buf := make([]byte, 2048)
	for {
		_ = r.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, _, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		raw := append([]byte(nil), buf[:n]...)
		plain := openTestReplyFor(r.t, r.b, raw)
		hdr, hdrLen, err := message.UnmarshalHeader(plain)
		if err != nil {
			return
		}
		proto, _, err := message.UnmarshalProtocolHeader(plain[hdrLen:])
		if err != nil {
			return
		}
		if proto.ProtocolID == mrp.SecureChannelProtocolID && mrp.SCOpcode(proto.Opcode) == mrp.StandaloneAckOpcode {
			continue
		}
		r.got <- raw
		if proto.Opcode == im.OpcodeReportData && !r.silent.Load() {
			r.b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: hdr.SessionID, ExchangeID: proto.ExchangeID, Initiator: proto.Initiator}, contract.StatusSuccess)
		}
	}
}

// send dispatches one IM request on exchange and returns the n IM
// messages the bridge answers with.
func (r *traceRun) send(exchange datatype.ExchangeID, opcode uint8, payload []byte, n int) [][]byte {
	r.t.Helper()
	proto := headerBytes(message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: opcode, ExchangeID: exchange, Initiator: true})
	if err := r.b.dispatch(context.Background(), secureTestDatagram(r.t, r.b, proto, payload), routeOf(r.conn.LocalAddr())); err != nil {
		r.t.Fatalf("dispatch opcode 0x%02X: %v", opcode, err)
	}
	return r.take(n)
}

// take returns the next n IM messages the bridge sent.
func (r *traceRun) take(n int) [][]byte {
	r.t.Helper()
	out := make([][]byte, 0, n)
	// A failure bound, not a wait: a message the bridge sends arrives at
	// once; only a broken path runs into it.
	ctx, cancel := context.WithTimeout(r.t.Context(), 5*time.Second)
	defer cancel()
	for range n {
		select {
		case m, ok := <-r.got:
			if !ok {
				r.t.Fatalf("peer closed after %d of %d messages", len(out), n)
			}
			out = append(out, m)
		case <-ctx.Done():
			r.t.Fatalf("got %d of %d messages", len(out), n)
		}
	}
	return out
}

func onOffPath() im.ConcreteAttributePath {
	return im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x0006, Attribute: 0x4001, HasEndpoint: true, HasCluster: true, HasAttribute: true}
}

func tlvBytes(t *testing.T, marshal func(*tlv.Encoder)) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	marshal(enc)
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// interact runs a Read, a timed Write, an Invoke, a Subscribe and the
// flushed report of a change against r and returns every IM message the
// bridge sent, raw.
func (r *traceRun) interact(changeCtxs []context.Context) [][]byte {
	t := r.t
	all := make([][]byte, 0, 8)
	all = append(all, r.send(0x21, im.OpcodeReadRequest, tlvBytes(t, versiontest.At(im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{onOffPath()}}.MarshalTLV)), 1)...)
	all = append(all, r.send(0x22, im.OpcodeTimedRequest, timedRequestBytes(t, 5000), 1)...)
	all = append(all, r.send(0x22, im.OpcodeWriteRequest, writeRequestBytes(t, im.WriteRequest{TimedRequest: true, Writes: []im.AttributeWrite{
		{Path: onOffPath(), Value: im.AttributeValue{Value: uint16(7)}},
	}}), 1)...)
	all = append(all, r.send(0x23, im.OpcodeInvokeRequest, encodeTimedTestInvokeRequest(t, false, im.ConcreteCommandPath{Endpoint: 0, Cluster: 0x0006, Command: 0x02}), 1)...)
	all = append(all, r.send(0x24, im.OpcodeSubscribeRequest, tlvBytes(t, versiontest.At(im.SubscribeRequest{
		AttributeRequests: []im.ConcreteAttributePath{onOffPath()}, MinIntervalFloor: 1, MaxIntervalCeiling: 60,
	}.MarshalTLV)), 2)...)
	// Changes told through the notify seam, each with its context, then
	// the session's flush carries them in one report.
	root := r.b.Topology().FindByID(0)
	for _, ctx := range changeCtxs {
		r.b.reportServerChange(ctx, r.mgr, root, 0x0006, contract.Change{Attributes: []datatype.AttributeID{0x4001}, Origin: contract.OriginHostSet}, false)
	}
	r.mgr.FlushSession(context.Background(), paseTestSessionID)
	all = append(all, r.take(1)...)
	return all
}

// faultyTracer is a tracer whose fault is mode: "start" panics in
// StartSpan, "span" begins a span whose every method but Recording
// panics, "nil" hands back a nil Span.
type faultyTracer struct{ mode string }

func (f faultyTracer) StartSpan(ctx context.Context, _ string, _ contract.SpanStart) (context.Context, contract.Span) {
	switch f.mode {
	case "start":
		panic("faultyTracer: StartSpan")
	case "nil":
		return ctx, nil
	}
	return ctx, panickingSpan{}
}

// panickingSpan records, and panics in every call that is not Recording.
type panickingSpan struct{}

func (panickingSpan) Recording() bool               { return true }
func (panickingSpan) SetAttributes(...slog.Attr)    { panic("panickingSpan: SetAttributes") }
func (panickingSpan) AddEvent(string, ...slog.Attr) { panic("panickingSpan: AddEvent") }
func (panickingSpan) Fail(error)                    { panic("panickingSpan: Fail") }
func (panickingSpan) End()                          { panic("panickingSpan: End") }

// TestIMTracingIsObservationOnly is rule T1 on the wire: the Read, the
// timed Write, the Invoke, the Subscribe with its priming report and a
// flushed subscription report go out byte for byte the same — sealed,
// as the peer receives them — without a tracer and with one, recording or
// hostile: a StartSpan that hands back context.Background, a cancelled
// context or nil, one that panics, a span that panics in SetAttributes,
// AddEvent, Fail and End, a nil span. Each run draws the same randomness
// (the DataVersions, the exchange ids), so the bytes are comparable; not
// parallel, as cryptotest.SetGlobalRandom requires.
func TestIMTracingIsObservationOnly(t *testing.T) {
	run := func(t *testing.T, ret func(module, withSpan context.Context) context.Context, traced bool, faulty contract.Tracer) (got [][]byte) {
		t.Helper()
		cryptotest.SetGlobalRandom(t, 812)
		inBubble(t, func(t *testing.T) {
			tracer := faulty
			var rec *tracetest.Recorder
			if traced {
				rec = tracetest.New(t)
				rec.Return = ret
				tracer = rec
			}
			got = newTraceRun(t, tracer).interact([]context.Context{context.Background()})
			if rec == nil {
				return
			}
			for _, name := range []string{contract.SpanIMRead, contract.SpanIMWrite, contract.SpanIMInvoke, contract.SpanIMSubscribe, contract.SpanIMReport, contract.SpanClusterInvoke, contract.SpanClusterWrite} {
				if n := len(rec.Named(name)); n != 1 {
					t.Errorf("%d %s spans, want 1", n, name)
				}
			}
			rec.RequireEnded(t)
		})
		return got
	}
	var want [][]byte
	t.Run("untraced", func(t *testing.T) { want = run(t, nil, false, nil) })
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name   string
		ret    func(module, withSpan context.Context) context.Context
		faulty contract.Tracer
	}{
		{"recording", nil, nil},
		{"background", func(context.Context, context.Context) context.Context { return context.Background() }, nil},
		{"cancelled", func(context.Context, context.Context) context.Context { return cancelled }, nil},
		{"nil", func(context.Context, context.Context) context.Context { return nil }, nil},
		{"start-panics", nil, faultyTracer{mode: "start"}},
		{"span-panics", nil, faultyTracer{mode: "span"}},
		{"nil-span", nil, faultyTracer{mode: "nil"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, tc.ret, tc.faulty == nil, tc.faulty)
			if len(got) != len(want) {
				t.Fatalf("%d IM messages with the tracer, %d without", len(got), len(want))
			}
			for i := range want {
				if !bytes.Equal(got[i], want[i]) {
					t.Errorf("message %d differs with the tracer:\n got % X\nwant % X", i, got[i], want[i])
				}
			}
		})
	}
}

// only returns the one span named name.
func only(t *testing.T, rec *tracetest.Recorder, name string) tracetest.Record {
	t.Helper()
	got := rec.Named(name)
	if len(got) != 1 {
		t.Fatalf("%d %s spans, want 1", len(got), name)
	}
	return got[0]
}

// wantAttrs fails for every attribute of rec that is not want.
func wantAttrs(t *testing.T, rec tracetest.Record, want ...slog.Attr) {
	t.Helper()
	for _, a := range want {
		got, ok := rec.Attrs[a.Key]
		if !ok {
			t.Errorf("%s: no %s", rec.Name, a.Key)
			continue
		}
		if !got.Equal(a.Value) {
			t.Errorf("%s: %s = %v, want %v", rec.Name, a.Key, got, a.Value)
		}
	}
}

// TestIMServerSpans: each request served is a server span with its
// outcome — the counts, the flags, the session, the status — and the
// cluster call under a Write or an Invoke is an internal span, the child
// of the request's, under which the cluster server runs (rule T3). A
// report the node pushes is a client span linked to the changes it
// carries.
func TestIMServerSpans(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rec := tracetest.New(t)
		run := newTraceRun(t, rec)
		// The contexts of two changes, each carrying a span of the host's.
		changes := make([]context.Context, 0, 2)
		for range 2 {
			ctx, sp := rec.StartSpan(context.Background(), contract.SpanClusterWrite, contract.SpanStart{})
			sp.End()
			changes = append(changes, ctx)
		}
		run.interact(changes)
		rec.RequireEnded(t)

		session := slog.Int(contract.TraceSessionID, int(paseTestSessionID))
		pase := slog.String(contract.TraceSessionType, "pase")
		success := slog.String(contract.TraceStatus, contract.StatusSuccess.String())

		read := only(t, rec, contract.SpanIMRead)
		if read.Kind != contract.SpanServer || read.Err != nil {
			t.Errorf("read: kind %v, err %v", read.Kind, read.Err)
		}
		wantAttrs(t, read, session, pase, success,
			slog.Int(contract.TraceExchangeID, 0x21),
			slog.Int(contract.TracePaths, 1), slog.Int(contract.TraceEventPaths, 0),
			slog.Bool(contract.TraceFabricFiltered, false),
			slog.Int(contract.TraceAttributeReports, 1), slog.Int(contract.TraceChunks, 1))

		write := only(t, rec, contract.SpanIMWrite)
		wantAttrs(t, write, session, pase, success,
			slog.Int(contract.TraceExchangeID, 0x22), slog.Int(contract.TracePaths, 1),
			slog.Bool(contract.TraceTimed, true), slog.Bool(contract.TraceSuppressResponse, false))
		invoke := only(t, rec, contract.SpanIMInvoke)
		wantAttrs(t, invoke, session, pase, success,
			slog.Int(contract.TraceExchangeID, 0x23), slog.Int(contract.TracePaths, 1),
			slog.Bool(contract.TraceTimed, false))
		ci := only(t, rec, contract.SpanClusterInvoke)
		if ci.Parent != invoke.ID || ci.Kind != contract.SpanInternal {
			t.Errorf("cluster invoke: parent %d kind %v, want parent %d internal", ci.Parent, ci.Kind, invoke.ID)
		}
		wantAttrs(t, ci, success, slog.Int(contract.TraceEndpoint, 0),
			slog.Uint64(contract.TraceCluster, 0x0006), slog.Uint64(contract.TraceCommand, 0x02))

		written, invoked := run.srv.spans()
		if len(invoked) != 1 || invoked[0] != ci.ID {
			t.Errorf("the server's invoke ran under span %v, want [%d]", invoked, ci.ID)
		}
		if len(written) != 1 {
			t.Fatalf("server written %d times", len(written))
		}
		clusterWrite, ok := rec.Span(written[0])
		if !ok || clusterWrite.Name != contract.SpanClusterWrite || clusterWrite.Parent != write.ID {
			t.Errorf("the server's write ran under %+v, want a cluster write span under %d", clusterWrite, write.ID)
		}
		wantAttrs(t, clusterWrite, success, slog.Int(contract.TraceEndpoint, 0),
			slog.Uint64(contract.TraceCluster, 0x0006), slog.Uint64(contract.TraceAttribute, 0x4001))

		sub := only(t, rec, contract.SpanIMSubscribe)
		wantAttrs(t, sub, session, pase, success,
			slog.Int(contract.TracePaths, 1), slog.Int(contract.TraceMinInterval, 1),
			slog.Int(contract.TraceMaxInterval, 60))
		if _, ok := sub.Attrs[contract.TraceSubscriptionID]; !ok {
			t.Error("subscribe: no subscription id")
		}

		report := only(t, rec, contract.SpanIMReport)
		if report.Kind != contract.SpanClient || report.Err != nil || report.Parent != 0 {
			t.Errorf("report: kind %v, err %v, parent %d", report.Kind, report.Err, report.Parent)
		}
		if len(report.Links) != 2 || report.Links[0] != 1 || report.Links[1] != 2 {
			t.Errorf("report links %v, want the changes' spans [1 2]", report.Links)
		}
		wantAttrs(t, report, session, slog.Int(contract.TraceAttributeReports, 1),
			slog.Int(contract.TraceEventReports, 0), slog.Int(contract.TraceChunks, 1))
		if report.Attrs[contract.TraceSubscriptionID].Uint64() != sub.Attrs[contract.TraceSubscriptionID].Uint64() {
			t.Error("report and subscribe name different subscriptions")
		}
	})
}

// TestIMReportLinksCapped: a report links to the first eight changes that
// marked it dirty, however many there were (maxReportLinks).
func TestIMReportLinksCapped(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rec := tracetest.New(t)
		run := newTraceRun(t, rec)
		changes := make([]context.Context, 0, 11)
		for range 11 {
			ctx, sp := rec.StartSpan(context.Background(), contract.SpanClusterWrite, contract.SpanStart{})
			sp.End()
			changes = append(changes, ctx)
		}
		run.interact(changes)
		report := only(t, rec, contract.SpanIMReport)
		if want := []int{1, 2, 3, 4, 5, 6, 7, 8}; !slices.Equal(report.Links, want) {
			t.Errorf("report links %v, want %v", report.Links, want)
		}
		rec.RequireEnded(t)
	})
}

// TestIMServerSpanStatusRule: a status meant for the requester is the
// span's matter.status and fails nothing (an empty Subscribe is
// INVALID_ACTION, a request that does not decode too); a status that says
// the node could not serve fails the span.
func TestIMServerSpanStatusRule(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rec := tracetest.New(t)
		run := newTraceRun(t, rec)
		run.send(0x31, im.OpcodeSubscribeRequest, tlvBytes(t, versiontest.At(im.SubscribeRequest{MaxIntervalCeiling: 60}.MarshalTLV)), 1)
		// A Read whose struct is never closed: dispatch returns the decode
		// error, the peer gets its status.
		proto := headerBytes(message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeReadRequest, ExchangeID: 0x32, Initiator: true})
		if err := run.b.dispatch(context.Background(), secureTestDatagram(t, run.b, proto, []byte{0x15}), routeOf(run.conn.LocalAddr())); err == nil {
			t.Fatal("an undecodable Read dispatched without an error")
		}
		run.take(1)
		rec.RequireEnded(t)
		sub := only(t, rec, contract.SpanIMSubscribe)
		if sub.Err != nil {
			t.Errorf("an empty Subscribe failed its span: %v", sub.Err)
		}
		wantAttrs(t, sub, slog.String(contract.TraceStatus, contract.StatusInvalidAction.String()))
		read := only(t, rec, contract.SpanIMRead)
		if read.Err != nil {
			t.Errorf("an undecodable Read failed its span: %v", read.Err)
		}
		if _, ok := read.Attrs[contract.TraceStatus]; !ok {
			t.Error("an undecodable Read noted no status")
		}
	})

	for _, status := range []contract.Status{contract.StatusFailure, contract.StatusBusy, contract.StatusResourceExhausted} {
		rec := tracetest.New(t)
		b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
		b.AttachTracer(rec)
		_, tr := b.beginIMTrace(context.Background(), contract.SpanIMInvoke, contract.SpanServer)
		tr.served = true
		tr.noteStatus(status)
		tr.finish(nil)
		if got := only(t, rec, contract.SpanIMInvoke); !got.Ended || got.Err == nil {
			t.Errorf("answered %v: ended %v, err %v; want ended and failed", status, got.Ended, got.Err)
		}
	}
}

// TestIMTracingOffAllocatesNothing is rule T5 for the bridge's IM span
// sites: without a tracer the lookups and notes of a request allocate
// nothing.
func TestIMTracingOffAllocatesNothing(t *testing.T) {
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	ctx := context.Background()
	allocs := testing.AllocsPerRun(100, func() {
		c, tr := b.beginIMTrace(ctx, contract.SpanIMInvoke, contract.SpanServer)
		t2 := b.imTraceOf(c)
		t2.noteStatus(contract.StatusSuccess)
		t2.noteSubject(contract.Subject{})
		t2.noteReports(1, 1)
		t2.noteChunks(1)
		if t2.recording() {
			t2.span.SetAttributes(slog.Int(contract.TracePaths, 1))
		}
		tr.finish(nil)
	})
	if allocs != 0 {
		t.Errorf("the IM span sites allocate %v times without a tracer, want 0", allocs)
	}
}

// TestIMTraceSurvivesDetach: a request begun with a tracer keeps noting
// its outcome when the tracer is detached meanwhile — its status is the
// one answered, not a Success its finish would otherwise default to — as
// AttachTracer promises.
func TestIMTraceSurvivesDetach(t *testing.T) {
	rec := tracetest.New(t)
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	b.AttachTracer(rec)
	ctx, tr := b.beginIMTrace(context.Background(), contract.SpanIMInvoke, contract.SpanServer)
	tr.served = true
	b.AttachTracer(nil)
	b.imTraceOf(ctx).noteStatus(contract.StatusUnsupportedCommand)
	tr.finish(nil)
	tr.finish(nil) // a second finish neither ends twice nor counts down twice
	got := only(t, rec, contract.SpanIMInvoke)
	wantAttrs(t, got, slog.String(contract.TraceStatus, contract.StatusUnsupportedCommand.String()))
	if n := b.obs.tracedIM.Load(); n != 0 {
		t.Errorf("%d traced IM spans under way after finish, want 0", n)
	}
	if b.imTraceOf(ctx) != nil {
		t.Error("imTraceOf found an imTrace with no traced span under way")
	}
	rec.RequireEnded(t)
}

// TestIMFlushUnderRequestNotesNothingIntoIt: the reports a request's
// flush runs — one goroutine per subscription, on the request's context —
// note nothing into the request's imTrace, with the tracer still attached
// (each report its own span) and detached meanwhile (no span, the key
// shadowed); under the race detector two subscriptions would race on it
// otherwise.
func TestIMFlushUnderRequestNotesNothingIntoIt(t *testing.T) {
	for _, detach := range []bool{false, true} {
		name := "attached"
		if detach {
			name = "detached"
		}
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				rec := tracetest.New(t)
				r := newTraceRun(t, rec)
				for _, ex := range []datatype.ExchangeID{0x24, 0x25} {
					r.send(ex, im.OpcodeSubscribeRequest, tlvBytes(t, versiontest.At(im.SubscribeRequest{
						AttributeRequests: []im.ConcreteAttributePath{onOffPath()}, MinIntervalFloor: 1, MaxIntervalCeiling: 60,
					}.MarshalTLV)), 2)
				}
				ctx, req := r.b.beginIMTrace(context.Background(), contract.SpanIMInvoke, contract.SpanServer)
				if detach {
					r.b.AttachTracer(nil)
				}
				root := r.b.Topology().FindByID(0)
				r.b.reportServerChange(context.Background(), r.mgr, root, 0x0006, contract.Change{Attributes: []datatype.AttributeID{0x4001}, Origin: contract.OriginHostSet}, false)
				r.mgr.FlushSession(ctx, paseTestSessionID)
				r.take(2)
				if req.hasReports || req.hasChunks || req.hasExchange || req.err != nil {
					t.Errorf("the flush noted into the request's imTrace: reports %v, chunks %v, exchange %v, err %v",
						req.hasReports, req.hasChunks, req.hasExchange, req.err)
				}
				req.finish(nil)
				rec.RequireEnded(t)
			})
		})
	}
}

// TestIMGroupSpans: a group Invoke and a group Write are server spans of
// the group session — its fabric, the group, the request's flags — and
// each command or write a member endpoint runs is a cluster span under
// it. Nothing is sent, so nothing differs on the wire.
func TestIMGroupSpans(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rec := tracetest.New(t)
		gh := newGroupsHarness(t, 2)
		gh.bridge.startGroupNetworking(&fakeMulticastMember{joined: map[string]bool{}})
		gh.bridge.AttachGroupMessaging(gh.groups)
		lamps := gh.lampIDs()
		key := bytes.Repeat([]byte{0xA3}, 16)
		gh.provisionGroup(t, 0x01A3, key, 0x0103, "Den", lamps[0], lamps[1])
		if err := gh.store.ReplaceACL(context.Background(), gh.fabric, []store.ACLEntry{
			{FabricIndex: gh.fabric, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup, Subjects: []uint64{0x0103}},
		}); err != nil {
			t.Fatal(err)
		}
		// Attached to the running bridge: the served dispatcher gets it too.
		gh.bridge.AttachTracer(rec)
		sender := newGroupSender(t, key)
		gh.deliver(sender.seal(0x0103, im.OpcodeInvokeRequest, groupInvoke(t, 0x0006, 0x02, nil)))
		gh.deliver(sender.seal(0x0103, im.OpcodeWriteRequest, groupWriteIdentifyTime(t, 30, true)))
		gh.expectSilence(t)
		rec.RequireEnded(t)

		group := func(more ...slog.Attr) []slog.Attr {
			return append([]slog.Attr{
				slog.String(contract.TraceSessionType, "group"),
				slog.Int(contract.TraceFabricIndex, int(gh.fabric)),
				slog.Int(contract.TraceGroupID, 0x0103),
				slog.Int(contract.TracePaths, 1),
				slog.String(contract.TraceStatus, contract.StatusSuccess.String()),
			}, more...)
		}
		invoke := only(t, rec, contract.SpanIMInvoke)
		wantAttrs(t, invoke, group()...)
		write := only(t, rec, contract.SpanIMWrite)
		wantAttrs(t, write, group(slog.Bool(contract.TraceSuppressResponse, true))...)
		if invoke.Kind != contract.SpanServer || invoke.Err != nil || write.Err != nil {
			t.Errorf("group spans: kind %v, errs %v %v", invoke.Kind, invoke.Err, write.Err)
		}
		for _, c := range rec.Named(contract.SpanClusterInvoke) {
			if c.Parent != invoke.ID {
				t.Errorf("cluster invoke %d under %d, want %d", c.ID, c.Parent, invoke.ID)
			}
		}
		if n := len(rec.Named(contract.SpanClusterInvoke)); n != 2 {
			t.Errorf("%d cluster invokes, want one per member lamp", n)
		}
		for _, c := range rec.Named(contract.SpanClusterWrite) {
			if c.Parent != write.ID {
				t.Errorf("cluster write %d under %d, want %d", c.ID, c.Parent, write.ID)
			}
		}
	})
}

// TestIMReportSpanFailsUnacknowledged: a pushed report the peer never
// answers fails its span.
func TestIMReportSpanFailsUnacknowledged(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rec := tracetest.New(t)
		run := newTraceRun(t, rec)
		run.send(0x41, im.OpcodeSubscribeRequest, tlvBytes(t, versiontest.At(im.SubscribeRequest{
			AttributeRequests: []im.ConcreteAttributePath{onOffPath()}, MaxIntervalCeiling: 60,
		}.MarshalTLV)), 2)
		run.silent.Store(true)
		run.b.reportServerChange(context.Background(), run.mgr, run.b.Topology().FindByID(0), 0x0006, contract.Change{Attributes: []datatype.AttributeID{0x4001}, Origin: contract.OriginHostSet}, false)
		run.mgr.FlushSession(context.Background(), paseTestSessionID)
		run.take(1)
		rec.RequireEnded(t)
		if report := only(t, rec, contract.SpanIMReport); report.Err == nil {
			t.Error("an unanswered report did not fail its span")
		}
	})
}
