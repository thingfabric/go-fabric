// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
	"thingfabric.dev/go-fabric/tlv"
)

// tracedScripted is newScripted with the recorder as the manager's
// tracer, and an interaction bound to its session.
func tracedScripted(t *testing.T) (*scripted, *tracetest.Recorder, *interaction.Interaction) {
	t.Helper()
	rec := tracetest.New(t)
	s := newScriptedTraced(t, nil, 1, 0x2222, rec)
	return s, rec, interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
}

// oneSpan returns the single span named name, of kind kind.
func oneSpan(t *testing.T, rec *tracetest.Recorder, name string, kind contract.SpanKind) tracetest.Record {
	t.Helper()
	spans := rec.Named(name)
	if len(spans) != 1 {
		t.Fatalf("%d %s spans, want 1 (all %+v)", len(spans), name, rec.Spans())
	}
	if spans[0].Kind != kind {
		t.Errorf("%s kind %v, want %v", name, spans[0].Kind, kind)
	}
	return spans[0]
}

// checkAttrs fails the test for every attribute of sp that is not want's.
func checkAttrs(t *testing.T, sp tracetest.Record, want map[string]any) {
	t.Helper()
	for k, v := range want {
		got, ok := sp.Attrs[k]
		if !ok {
			t.Errorf("%s: %s missing", sp.Name, k)
			continue
		}
		if got.Any() != v {
			t.Errorf("%s: %s = %v (%T), want %v (%T)", sp.Name, k, got.Any(), got.Any(), v, v)
		}
	}
}

// exchangeAttrs are the attributes of the scripted session's exchange xid.
func exchangeAttrs(xid uint16) map[string]any {
	return map[string]any{
		contract.TraceSessionID:   int64(0x0101),
		contract.TraceExchangeID:  int64(xid),
		contract.TraceFabricIndex: int64(1),
		contract.TraceNodeID:      uint64(0x2222),
	}
}

func merge(ms ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, m := range ms {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

type invokeOutcome struct {
	res interaction.Result
	err error
}

// TestClientInvokeSpan (concept v16 §E, the client rule): an invoke is a
// matter.im.invoke client span with its one command's path and the
// exchange's ids, its reliable send a child; a command answered with a
// status other than Success fails it and names the status.
func TestClientInvokeSpan(t *testing.T) {
	t.Parallel()
	s, rec, c := tracedScripted(t)
	done := make(chan invokeOutcome, 1)
	go func() {
		res, err := c.Invoke(context.Background(), armPath.Endpoint, gencomm.ArmFailSafeRequest{ExpiryLengthSeconds: 60}, interaction.InvokeOptions{})
		done <- invokeOutcome{res, err}
	}()
	req := s.next(t)
	s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeInvokeResponse, invokeResponse(t, false,
		im.InvokeResponseEntry{Path: armPath, IsStatus: true, Status: im.StatusIB{Status: contract.StatusConstraintError}}))
	out := await(t, done)
	var se *interaction.StatusError
	if !errors.As(out.err, &se) || se.Status != contract.StatusConstraintError {
		t.Fatalf("Invoke = %v, want a ConstraintError StatusError", out.err)
	}
	sp := oneSpan(t, rec, contract.SpanIMInvoke, contract.SpanClient)
	if !errors.As(sp.Err, &se) {
		t.Errorf("span failure %v, want the StatusError", sp.Err)
	}
	checkAttrs(t, sp, merge(exchangeAttrs(uint16(req.proto.ExchangeID)), map[string]any{
		contract.TracePaths:            int64(1),
		contract.TraceEndpoint:         int64(armPath.Endpoint),
		contract.TraceCluster:          uint64(armPath.Cluster),
		contract.TraceCommand:          uint64(armPath.Command),
		contract.TraceTimed:            false,
		contract.TraceSuppressResponse: false,
		contract.TraceStatus:           contract.StatusConstraintError.String(),
	}))
	if mrpSpan := oneSpan(t, rec, contract.SpanMRPSend, contract.SpanClient); mrpSpan.Parent != sp.ID {
		t.Errorf("matter.mrp.send parent %d, want the invoke's %d", mrpSpan.Parent, sp.ID)
	}
	rec.RequireEnded(t)
}

type readOutcome struct {
	rep *interaction.Report
	err error
}

// TestClientReadSpan (concept v16 §E): a read is a matter.im.read client
// span with its path, the report's counts and no failure.
func TestClientReadSpan(t *testing.T) {
	t.Parallel()
	s, rec, c := tracedScripted(t)
	done := make(chan readOutcome, 1)
	go func() {
		rep, err := c.Read(context.Background(), interaction.ReadRequest{Attributes: []im.ConcreteAttributePath{onOff}})
		done <- readOutcome{rep, err}
	}()
	req := s.next(t)
	s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeReportData, reportChunk(t, false, true,
		data(onOff, func(e *tlv.Encoder, tag tlv.Tag) { e.PutBool(tag, true) })))
	if out := await(t, done); out.err != nil {
		t.Fatal(out.err)
	}
	sp := oneSpan(t, rec, contract.SpanIMRead, contract.SpanClient)
	if sp.Err != nil {
		t.Errorf("span failure %v", sp.Err)
	}
	checkAttrs(t, sp, merge(exchangeAttrs(uint16(req.proto.ExchangeID)), map[string]any{
		contract.TracePaths:            int64(1),
		contract.TraceFabricFiltered:   true,
		contract.TraceEndpoint:         int64(1),
		contract.TraceCluster:          uint64(6),
		contract.TraceAttribute:        uint64(0),
		contract.TraceAttributeReports: int64(1),
		contract.TraceEventReports:     int64(0),
		contract.TraceChunks:           int64(1),
	}))
	rec.RequireEnded(t)
}

// TestClientWriteSpan (concept v16 §E, the client rule): a write answered
// with a StatusResponse is a failed matter.im.write span naming the status.
func TestClientWriteSpan(t *testing.T) {
	t.Parallel()
	s, rec, c := tracedScripted(t)
	done := make(chan error, 1)
	go func() {
		_, err := c.Write(context.Background(), []interaction.WriteRequest{{Path: onOff, Value: stringValue("x")}}, interaction.WriteOptions{})
		done <- err
	}()
	req := s.next(t)
	s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeStatusResponse, statusResponse(t, contract.StatusUnsupportedAccess))
	if err := await(t, done); err == nil {
		t.Fatal("Write succeeded")
	}
	sp := oneSpan(t, rec, contract.SpanIMWrite, contract.SpanClient)
	if sp.Err == nil {
		t.Error("span not failed")
	}
	checkAttrs(t, sp, merge(exchangeAttrs(uint16(req.proto.ExchangeID)), map[string]any{
		contract.TracePaths:            int64(1),
		contract.TraceAttribute:        uint64(0),
		contract.TraceTimed:            false,
		contract.TraceSuppressResponse: false,
		contract.TraceStatus:           contract.StatusUnsupportedAccess.String(),
	}))
	rec.RequireEnded(t)
}

// TestClientSubscribeAndReportSpans (concept v16 §E): a subscribe is a
// matter.im.subscribe client span with the granted id and interval; a
// report the peer pushes is a matter.im.report server span with its
// subscription and counts; one for an unknown subscription is answered
// InvalidSubscription — the requester's status, no failure.
func TestClientSubscribeAndReportSpans(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rec := tracetest.New(t)
		s := newScriptedTraced(t, nil, 1, 0x2222, rec)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		reg.Register(s.mgr)
		t.Cleanup(func() { s.mgr.SetProtocolHandler(im.InteractionModelProtocolID, nil) })
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Subscriptions: reg})
		updates := make(chan *interaction.Report, 4)
		sub := subscribed(t, s, c, interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{onOff},
			Updated:    func(_ context.Context, r *interaction.Report) error { updates <- r; return nil },
		}, 5)
		<-updates
		subSpan := oneSpan(t, rec, contract.SpanIMSubscribe, contract.SpanClient)
		checkAttrs(t, subSpan, map[string]any{
			contract.TraceSubscriptionID: uint64(5),
			contract.TraceMaxInterval:    int64(30),
			contract.TraceMinInterval:    int64(interaction.DefaultMinIntervalFloor.Seconds()),
			contract.TracePaths:          int64(1),
			contract.TraceEventPaths:     int64(0),
		})

		s.push(t, 0x7001, im.OpcodeReportData, pushedReport(t, 5, true, false, false, true))
		s.ackPushed(t, expectStatus(t, s, contract.StatusSuccess))
		<-updates
		s.push(t, 0x7002, im.OpcodeReportData, pushedReport(t, 9, true, false, false, true))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidSubscription))
		synctest.Wait()

		reports := rec.Named(contract.SpanIMReport)
		if len(reports) != 2 {
			t.Fatalf("%d matter.im.report spans, want 2", len(reports))
		}
		for _, sp := range reports {
			if sp.Kind != contract.SpanServer || sp.Err != nil {
				t.Errorf("report span kind %v err %v, want server without failure", sp.Kind, sp.Err)
			}
		}
		checkAttrs(t, reports[0], merge(exchangeAttrs(0x7001), map[string]any{
			contract.TraceSubscriptionID:   uint64(5),
			contract.TraceAttributeReports: int64(1),
			contract.TraceChunks:           int64(1),
		}))
		checkAttrs(t, reports[1], map[string]any{
			contract.TraceSubscriptionID: uint64(9),
			contract.TraceStatus:         contract.StatusInvalidSubscription.String(),
		})
		sub.Close()
		synctest.Wait()
		rec.RequireEnded(t)
	})
}

// TestServedRequestSpans (concept v16 §E, the server rule): an invoke the
// controller serves is a matter.im.invoke server span; one refused with
// InvalidAction or TimedRequestMismatch — statuses meant for the
// requester — names the status and does not fail.
func TestServedRequestSpans(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rec := tracetest.New(t)
		s := newScriptedTraced(t, nil, 1, 0x2222, rec)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		reg.Register(s.mgr)
		t.Cleanup(func() { s.mgr.SetProtocolHandler(im.InteractionModelProtocolID, nil) })
		d := &fakeDispatcher{sizes: map[uint32]int{0: 400, 1: 400, 20: 10}}
		serve(t, s, reg, interaction.ServerConfig{Dispatcher: d, Qualities: plainQualities{}})

		s.push(t, 0x7301, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 20))
		s.ackPushed(t, expectOpcode(t, s, im.OpcodeInvokeResponse))
		s.push(t, 0x7302, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 0, 1))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidAction))
		s.push(t, 0x7303, im.OpcodeInvokeRequest, invokeRequest(t, true, false, 20))
		s.ackPushed(t, expectStatus(t, s, contract.StatusTimedRequestMismatch))
		synctest.Wait()

		spans := rec.Named(contract.SpanIMInvoke)
		if len(spans) != 3 {
			t.Fatalf("%d matter.im.invoke spans, want 3", len(spans))
		}
		for i, want := range []struct {
			xid    uint16
			paths  int64
			status contract.Status
		}{{0x7301, 1, contract.StatusSuccess}, {0x7302, 2, contract.StatusInvalidAction}, {0x7303, 1, contract.StatusTimedRequestMismatch}} {
			sp := spans[i]
			if sp.Kind != contract.SpanServer || sp.Err != nil {
				t.Errorf("served span %d kind %v err %v, want server without failure", i, sp.Kind, sp.Err)
			}
			checkAttrs(t, sp, merge(exchangeAttrs(want.xid), map[string]any{
				contract.TracePaths:  want.paths,
				contract.TraceStatus: want.status.String(),
			}))
		}
		rec.RequireEnded(t)
	})
}

// TestServedRequestSpanFailsWhenUnanswered (concept v16 §E, the server
// rule): a served invoke whose response the peer never acknowledges could
// not be served, so its span fails with the send's error.
func TestServedRequestSpanFailsWhenUnanswered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rec := tracetest.New(t)
		s := newScriptedTraced(t, nil, 1, 0x2222, rec)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		reg.Register(s.mgr)
		t.Cleanup(func() { s.mgr.SetProtocolHandler(im.InteractionModelProtocolID, nil) })
		d := &fakeDispatcher{sizes: map[uint32]int{20: 10}}
		serve(t, s, reg, interaction.ServerConfig{Dispatcher: d, Qualities: plainQualities{}})

		s.push(t, 0x7311, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 20))
		expectOpcode(t, s, im.OpcodeInvokeResponse)
		for range 64 {
			synctest.Wait()
			if spans := rec.Named(contract.SpanIMInvoke); len(spans) == 1 && spans[0].Ended {
				break
			}
			if _, ok := s.clock.AdvanceToNext(); !ok {
				break
			}
		}
		synctest.Wait()
		sp := oneSpan(t, rec, contract.SpanIMInvoke, contract.SpanServer)
		var unresponsive *exchange.PeerUnresponsiveError
		if !sp.Ended || !errors.As(sp.Err, &unresponsive) {
			t.Fatalf("span ended %v failure %v, want ended with PeerUnresponsiveError", sp.Ended, sp.Err)
		}
		rec.RequireEnded(t)
	})
}

// TestProbeSpan (concept v16 §E, decided for probe.go): Probe does not
// run through Read, so it is a matter.im.read span of its own, failed
// with the error behind its false.
func TestProbeSpan(t *testing.T) {
	t.Parallel()
	_, rec, c := tracedScripted(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c.Probe(ctx, interaction.ProbeOptions{}) {
		t.Fatal("a probe under a cancelled context succeeded")
	}
	sp := oneSpan(t, rec, contract.SpanIMRead, contract.SpanClient)
	if !errors.Is(sp.Err, context.Canceled) {
		t.Errorf("probe span failure %v, want context.Canceled", sp.Err)
	}
	checkAttrs(t, sp, map[string]any{contract.TracePaths: int64(0), contract.TraceFabricFiltered: false})
	rec.RequireEnded(t)
}

// TestClientSpansUnderHostileTracer (rule T2): a tracer that hands back a
// cancelled context does not cancel the interaction.
func TestClientSpansUnderHostileTracer(t *testing.T) {
	t.Parallel()
	rec := tracetest.New(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	rec.Return = func(context.Context, context.Context) context.Context { return cancelled }
	s := newScriptedTraced(t, nil, 1, 0x2222, rec)
	c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
	done := make(chan readOutcome, 1)
	go func() {
		rep, err := c.Read(context.Background(), interaction.ReadRequest{Attributes: []im.ConcreteAttributePath{onOff}})
		done <- readOutcome{rep, err}
	}()
	req := s.next(t)
	s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeReportData, reportChunk(t, false, true,
		data(onOff, func(e *tlv.Encoder, tag tlv.Tag) { e.PutBool(tag, true) })))
	if out := await(t, done); out.err != nil {
		t.Fatalf("Read under a hostile tracer = %v", out.err)
	}
	rec.RequireEnded(t)
}
