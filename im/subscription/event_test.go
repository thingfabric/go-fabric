// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package subscription_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// ---- helpers ----

// mkEventPath builds a ConcreteEventPath with endpoint, cluster and event
// all present.
func mkEventPath(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID) im.ConcreteEventPath {
	return im.ConcreteEventPath{
		Endpoint:    endpoint,
		Cluster:     cluster,
		Event:       event,
		HasEndpoint: true,
		HasCluster:  true,
		HasEvent:    true,
	}
}

// mkEventFiring builds an EventFiring with the given priority.
func mkEventFiring(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, priority im.EventPriority) subscription.EventFiring {
	return subscription.EventFiring{
		Path:     mkEventPath(endpoint, cluster, event),
		Number:   1,
		Priority: priority,
	}
}

// newEventManager builds a manager whose event source is a fresh event
// log, and the function that emits an event the way the bridge does:
// append to the log, then fan the numbered firing out.
func newEventManager(cfg subscription.Config) (m *subscription.Manager, fire func(subscription.EventFiring)) {
	m = newManager(cfg, nil)
	log := im.NewEventLog(versiontest.Profile())
	m.SetEventSource(log)
	return m, func(ev subscription.EventFiring) {
		ev.Number = appended(log, im.EventRecord{
			Priority: ev.Priority,
			Endpoint: ev.Path.Endpoint,
			Cluster:  ev.Path.Cluster,
			EventID:  ev.Path.Event,
			Payload:  uint8(1),
		}).Number
		m.OnEventFired(ev)
	}
}

// eventReporterCall captures one [subscription.EventsHook] call.
type eventReporterCall struct {
	sub    *subscription.Subscription
	events []im.EventReport
}

// chanEventReporter returns an EventsHook that sends to ch.
func chanEventReporter(ch chan eventReporterCall) subscription.EventsHook {
	return func(_ context.Context, sub *subscription.Subscription, events []im.EventReport) {
		ch <- eventReporterCall{sub: sub, events: events}
	}
}

// flushReporterCall is one [subscription.FlushHook] call.
type flushReporterCall struct {
	sub    *subscription.Subscription
	events []im.EventReport
	paths  []im.ConcreteAttributePath
}

// chanFlushReporter returns a FlushHook that sends to ch.
func chanFlushReporter(ch chan flushReporterCall) subscription.FlushHook {
	return func(_ context.Context, sub *subscription.Subscription, events []im.EventReport, paths []im.ConcreteAttributePath) {
		ch <- flushReporterCall{sub: sub, events: events, paths: paths}
	}
}

// urgentEventPath is mkEventPath with the subscriber's isUrgent flag: an
// event the path covers asks for a report (matter.js
// ServerSubscription.ts:404-412 at 2fc8945be).
func urgentEventPath(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID) im.ConcreteEventPath {
	p := mkEventPath(endpoint, cluster, event)
	p.IsUrgent = true
	return p
}

// defaultEventArgs builds SubscribeArgs with a single urgent event path
// covering (endpoint=1, cluster=0x003B, event=0x01) and a 1s
// MinIntervalFloor.
func defaultEventArgs() subscription.SubscribeArgs {
	return subscription.SubscribeArgs{
		FabricIndex:        1,
		PeerNodeID:         0xBEEF,
		SessionID:          10,
		MinIntervalFloor:   1,
		MaxIntervalCeiling: 60,
		AttributePaths:     []im.ConcreteAttributePath{}, // no attribute paths
		EventPaths: []im.ConcreteEventPath{
			urgentEventPath(1, 0x003B, 0x01),
		},
	}
}

// ---- Test: matching event path → reporter receives 1 EventReport ----

func TestOnEventFired_MatchingPath_ReporterReceivesOne(t *testing.T) {
	t.Parallel()
	ch := make(chan eventReporterCall, 4)
	m, fire := newEventManager(subscription.Config{Version: versiontest.Profile()})
	subscription.HooksOf(m).SetEvents(chanEventReporter(ch))

	sub, err := m.Subscribe(defaultEventArgs())
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	// Fire matching event.
	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityCritical))

	ctx := context.Background()
	// An urgent path's event is reported once MinIntervalFloor (1 s) has
	// elapsed since the subscription was admitted.
	subscriptionseam.Of(m).Tick(ctx, time.Now().Add(2*time.Second))

	select {
	case call := <-ch:
		if call.sub.ID != sub.ID {
			t.Errorf("wrong sub: %d vs %d", call.sub.ID, sub.ID)
		}
		if len(call.events) != 1 {
			t.Errorf("expected 1 event, got %d", len(call.events))
		}
	default:
		t.Fatal("EventReporter not called after matching OnEventFired + Tick")
	}
}

// ---- Test: non-matching event path → reporter receives 0 ----

// owingEventManager is a manager with one subscription past its floor that
// owes an event no urgent path asked for: a report goes out on the tick only
// if a later firing asks for one. The urgent path covers event 1 of cluster
// 0x003B on every endpoint.
func owingEventManager(t *testing.T) (m *subscription.Manager, fire func(subscription.EventFiring), reported func() int) {
	t.Helper()
	ch := make(chan eventReporterCall, 4)
	m, fire = newEventManager(subscription.Config{Version: versiontest.Profile()})
	subscription.HooksOf(m).SetEvents(chanEventReporter(ch))
	args := defaultEventArgs()
	urgent := urgentEventPath(0, 0x003B, 0x01)
	urgent.HasEndpoint = false
	args.EventPaths = []im.ConcreteEventPath{urgent, mkEventPath(1, 0x003B, 0x02)}
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	fire(mkEventFiring(1, 0x003B, 0x02, im.EventPriorityInfo))
	return m, fire, func() int {
		subscriptionseam.Of(m).Tick(context.Background(), time.Now().Add(2*time.Second)) // past MinIntervalFloor
		return len(ch)
	}
}

func TestOnEventFired_NonMatchingPath_ReporterSilent(t *testing.T) {
	t.Parallel()
	_, fire, reported := owingEventManager(t)

	// Fire a different cluster — no match.
	fire(mkEventFiring(1, 0x0006, 0x01, im.EventPriorityCritical))
	if n := reported(); n != 0 {
		t.Fatalf("EventReporter called %d time(s), want 0 for non-matching path", n)
	}
	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityInfo))
	if n := reported(); n != 1 {
		t.Fatalf("EventReporter called %d time(s) after a matching event, want 1", n)
	}
}

// ---- Test: two subscriptions with overlapping wildcards → both receive ----

func TestOnEventFired_TwoSubscriptions_BothReceive(t *testing.T) {
	t.Parallel()
	ch := make(chan eventReporterCall, 8)
	m, fire := newEventManager(subscription.Config{Version: versiontest.Profile()})
	subscription.HooksOf(m).SetEvents(chanEventReporter(ch))

	// Subscription A: wildcard endpoint, concrete cluster+event.
	argsA := subscription.SubscribeArgs{
		FabricIndex:        1,
		PeerNodeID:         0xA,
		SessionID:          11,
		MinIntervalFloor:   1,
		MaxIntervalCeiling: 60,
		AttributePaths:     []im.ConcreteAttributePath{},
		EventPaths: []im.ConcreteEventPath{
			{Cluster: 0x003B, HasCluster: true, Event: 0x01, HasEvent: true, IsUrgent: true},
		},
	}
	// Subscription B: concrete endpoint+cluster, wildcard event.
	argsB := subscription.SubscribeArgs{
		FabricIndex:        1,
		PeerNodeID:         0xB,
		SessionID:          12,
		MinIntervalFloor:   1,
		MaxIntervalCeiling: 60,
		AttributePaths:     []im.ConcreteAttributePath{},
		EventPaths: []im.ConcreteEventPath{
			{Endpoint: 1, HasEndpoint: true, Cluster: 0x003B, HasCluster: true, IsUrgent: true},
		},
	}

	if _, err := m.Subscribe(argsA); err != nil {
		t.Fatalf("Subscribe A: %v", err)
	}
	if _, err := m.Subscribe(argsB); err != nil {
		t.Fatalf("Subscribe B: %v", err)
	}

	// Fire concrete event (endpoint=1, cluster=0x003B, event=0x01). Both must match.
	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityCritical))

	ctx := context.Background()
	subscriptionseam.Of(m).Tick(ctx, time.Now().Add(2*time.Second))

	// Drain up to 2 calls.
	var calls []eventReporterCall
	for range 2 {
		select {
		case c := <-ch:
			calls = append(calls, c)
		default:
		}
	}
	if len(calls) != 2 {
		t.Errorf("expected 2 EventReporter calls (one per sub), got %d", len(calls))
	}
}

// ---- Test: Critical priority does not bypass MinIntervalFloor ----

// A Critical event is reported no sooner than any other: matter.js reads
// urgency from the subscriber's path (ServerSubscription.ts:404-412 at
// 2fc8945be), never from the event's priority, and the report an urgent
// event asks for waits for the floor (:468-477).
func TestOnEventFired_CriticalPriority_HonoursMinIntervalFloor(t *testing.T) {
	t.Parallel()
	ch := make(chan eventReporterCall, 4)
	cfg := subscription.Config{Version: versiontest.Profile(), MinIntervalFloorSeconds: 10}
	m, fire := newEventManager(cfg)
	subscription.HooksOf(m).SetEvents(chanEventReporter(ch))

	args := subscription.SubscribeArgs{
		FabricIndex:        1,
		PeerNodeID:         0xC,
		SessionID:          20,
		MinIntervalFloor:   10, // large floor
		MaxIntervalCeiling: 60,
		AttributePaths:     []im.ConcreteAttributePath{},
		EventPaths:         []im.ConcreteEventPath{urgentEventPath(1, 0x003B, 0x01)},
	}
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	t0 := time.Now()
	sub.TouchLastReport(t0)

	// Fire Critical event just 1s after last report (well within the 10s floor).
	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityCritical))
	subscriptionseam.Of(m).Tick(ctx, t0.Add(1*time.Second))
	if len(ch) != 0 {
		t.Fatal("EventReporter called for a Critical event inside the MinIntervalFloor window")
	}
	subscriptionseam.Of(m).Tick(ctx, t0.Add(10*time.Second))
	if len(ch) != 1 {
		t.Fatalf("EventReporter calls when the floor ends = %d, want 1", len(ch))
	}
}

// ---- Test: an urgent path's Info event waits for MinIntervalFloor ----

func TestOnEventFired_InfoPriority_WaitsForMinIntervalFloor(t *testing.T) {
	t.Parallel()
	ch := make(chan eventReporterCall, 4)
	cfg := subscription.Config{Version: versiontest.Profile(), MinIntervalFloorSeconds: 5}
	m, fire := newEventManager(cfg)
	subscription.HooksOf(m).SetEvents(chanEventReporter(ch))

	args := subscription.SubscribeArgs{
		FabricIndex:        1,
		PeerNodeID:         0xD,
		SessionID:          30,
		MinIntervalFloor:   5,
		MaxIntervalCeiling: 60,
		AttributePaths:     []im.ConcreteAttributePath{},
		EventPaths:         []im.ConcreteEventPath{urgentEventPath(1, 0x003B, 0x01)},
	}
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	t0 := time.Now()
	// Establish lastReport.
	subscriptionseam.Of(m).Tick(ctx, t0)
	for len(ch) > 0 {
		<-ch
	}

	// Fire Info-priority event.
	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityInfo))

	// Tick only 2s later — MinIntervalFloor (5s) not yet elapsed.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(2*time.Second))
	if len(ch) != 0 {
		t.Fatal("EventReporter fired before MinIntervalFloor elapsed for non-Critical event")
	}

	// Tick after 6s — floor elapsed now.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(6*time.Second))
	if len(ch) == 0 {
		t.Fatal("EventReporter not called after MinIntervalFloor elapsed for Info event")
	}
}

// ---- Test: OnEventFired with non-concrete path (HasEndpoint=false) is a no-op ----

func TestOnEventFired_NonConcretePath_IsNoOp(t *testing.T) {
	t.Parallel()
	m, _, reported := owingEventManager(t)

	// Path without HasEndpoint=true — must be rejected by OnEventFired,
	// though the subscribed path covers every endpoint.
	m.OnEventFired(subscription.EventFiring{
		Path: im.ConcreteEventPath{
			// HasEndpoint deliberately false
			Cluster: 0x003B, HasCluster: true,
			Event: 0x01, HasEvent: true,
		},
		Number:   2,
		Priority: im.EventPriorityCritical,
	})
	if n := reported(); n != 0 {
		t.Fatalf("EventReporter called %d time(s) for non-concrete path, want 0", n)
	}
}

// FlushFabric reports what the fabric's subscriptions owe at once — an
// Info event behind its min interval included — and leaves the session the
// caller excepts and the other fabrics' subscriptions alone. matter.js
// Fabric.leave calls closeSubscriptions(true) on every session of the fabric
// (packages/protocol/src/fabric/Fabric.ts:456-466 at 2fc8945be); the excepted
// session is this module's own parameter.
func TestFlushFabricReportsNowExceptTheInvokingSession(t *testing.T) {
	t.Parallel()
	ch := make(chan eventReporterCall, 8)
	m, fire := newEventManager(subscription.Config{Version: versiontest.Profile()})
	subscription.HooksOf(m).SetEvents(chanEventReporter(ch))
	flushes := make(chan flushReporterCall, 8)
	subscription.HooksOf(m).SetFlush(chanFlushReporter(flushes))

	args := defaultEventArgs()
	flushed, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	args.SessionID = 11
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe(invoking session): %v", err)
	}
	args.FabricIndex, args.SessionID = 2, 12
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe(other fabric): %v", err)
	}
	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityInfo))

	ctx := context.Background()
	subscriptionseam.Of(m).Tick(ctx, time.Now()) // inside every min interval: nothing is due
	select {
	case call := <-ch:
		t.Fatalf("a report of %d events went out on the tick", len(call.events))
	default:
	}

	m.FlushFabric(ctx, 1, 11)
	select {
	case call := <-ch:
		t.Fatalf("the flush went out through the event reporter, subscription %d", call.sub.ID)
	default:
	}
	select {
	case call := <-flushes:
		if call.sub.ID != flushed.ID || len(call.events) != 1 {
			t.Fatalf("flushed subscription %d with %d events, want %d with 1", call.sub.ID, len(call.events), flushed.ID)
		}
	default:
		t.Fatal("FlushFabric reported nothing")
	}
	select {
	case call := <-flushes:
		t.Fatalf("a second report went out, subscription %d", call.sub.ID)
	default:
	}
	m.FlushFabric(ctx, 1, 11) // nothing owed any more
	select {
	case call := <-flushes:
		t.Fatalf("a flush without pending data reported, subscription %d", call.sub.ID)
	default:
	}
}

// TestFlushFabricWaitsForTheReportInFlight: a subscription whose report
// the engine is sending at the moment of the flush is flushed once that
// report is done, not skipped — its queues were drained before the
// event arrived.
func TestFlushFabricWaitsForTheReportInFlight(t *testing.T) {
	t.Parallel()
	ch := make(chan flushReporterCall, 8)
	m, fire := newEventManager(subscription.Config{Version: versiontest.Profile()})
	subscription.HooksOf(m).SetFlush(chanFlushReporter(ch))
	sub, err := m.Subscribe(defaultEventArgs())
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	release := subscription.HoldReporting(sub)
	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityInfo))

	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		m.FlushFabric(context.Background(), 1, 0)
	}()
	select {
	case call := <-ch:
		t.Fatalf("flushed subscription %d while its report was in flight", call.sub.ID)
	case <-flushed:
		t.Fatal("FlushFabric returned while the report was in flight")
	case <-time.After(20 * time.Millisecond):
	}
	release()
	select {
	case call := <-ch:
		if call.sub.ID != sub.ID || len(call.events) != 1 {
			t.Fatalf("flushed subscription %d with %d events, want %d with 1", call.sub.ID, len(call.events), sub.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("FlushFabric reported nothing after the report in flight finished")
	}
	<-flushed

	// A flush whose context ends while the report is in flight gives up.
	release = subscription.HoldReporting(sub)
	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityInfo))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.FlushFabric(ctx, 1, 0)
	release()
	select {
	case call := <-ch:
		t.Fatalf("a flush with an ended context reported, subscription %d", call.sub.ID)
	default:
	}
}

// TestFlushFabricOneReportPerSubscription: the flush hands each
// subscription's events and dirty attributes to one flush reporter call —
// one report, as matter.js's #flush triggers one #sendUpdate carrying the
// attribute filter and the events together (ServerSubscription.ts:773-783,
// :538-561 at 2fc8945be) — and the ongoing reporters see nothing.
func TestFlushFabricOneReportPerSubscription(t *testing.T) {
	t.Parallel()
	events := make(chan eventReporterCall, 8)
	m, fire := newEventManager(subscription.Config{Version: versiontest.Profile()})
	subscription.HooksOf(m).SetEvents(chanEventReporter(events))
	attrPath := im.ConcreteAttributePath{Endpoint: 1, Cluster: 0x0006, Attribute: 0x0000}
	args := defaultEventArgs()
	args.AttributePaths = []im.ConcreteAttributePath{attrPath}
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	ctx := context.Background()
	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityInfo))
	m.OnAttributeChanged(attrPath)

	flushes := make(chan flushReporterCall, 8)
	subscription.HooksOf(m).SetFlush(chanFlushReporter(flushes))
	m.FlushFabric(ctx, 1, 0)
	select {
	case call := <-flushes:
		if call.sub.ID != sub.ID || len(call.events) != 1 || len(call.paths) != 1 || call.paths[0] != attrPath {
			t.Fatalf("flush of subscription %d carried %d events and paths %v, want %d with 1 event and [%v]",
				call.sub.ID, len(call.events), call.paths, sub.ID, attrPath)
		}
	default:
		t.Fatal("FlushFabric reported nothing")
	}
	select {
	case call := <-flushes:
		t.Fatalf("a second flush report went out, subscription %d", call.sub.ID)
	case call := <-events:
		t.Fatalf("the event reporter was called, subscription %d", call.sub.ID)
	default:
	}
}

// TestFlushFabricReportsBesideAReportInFlight: a subscription whose report
// in flight does not end holds back no other subscription's flush.
func TestFlushFabricReportsBesideAReportInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, fire := newEventManager(subscription.Config{Version: versiontest.Profile()})
		ctx, cancel := context.WithCancel(context.Background())
		stuck := map[uint32]bool{}
		flushed := make(chan uint32, 8)
		m.SetReportSender(func(ctx context.Context, sub *subscription.Subscription, r subscription.Report) {
			if r.Flush {
				flushed <- sub.ID
				return
			}
			<-ctx.Done() // the report whose answer does not come
		})
		args := defaultEventArgs()
		for sid := range datatype.SessionID(4) {
			args.SessionID = 20 + sid
			sub, err := m.Subscribe(args)
			if err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			stuck[sub.ID] = true
		}
		fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityInfo))
		go subscriptionseam.Of(m).Tick(ctx, time.Now().Add(time.Hour))
		synctest.Wait()
		args.SessionID = 30
		answering, err := m.Subscribe(args)
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityInfo))

		flushCtx, giveUp := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); m.FlushFabric(flushCtx, args.FabricIndex, 0) }()
		synctest.Wait()
		select {
		case id := <-flushed:
			if id != answering.ID {
				t.Errorf("flushed subscription %d, want %d", id, answering.ID)
			}
		default:
			t.Errorf("subscription %d was not flushed while the reports of %d others are in flight", answering.ID, len(stuck))
		}
		giveUp()
		<-done
		cancel()
		synctest.Wait()
	})
}
