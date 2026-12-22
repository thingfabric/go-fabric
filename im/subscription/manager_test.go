// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package subscription_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
)

// ---- helpers ----

// mkPath builds a fully-concrete ConcreteAttributePath (all Has* = true).
func mkPath(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attribute datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{
		Endpoint:     endpoint,
		Cluster:      cluster,
		Attribute:    attribute,
		HasEndpoint:  true,
		HasCluster:   true,
		HasAttribute: true,
	}
}

// mkWildcardPath builds a path where only the supplied dimensions are
// constrained. Pass 0 for a dimension to leave it as a wildcard
// (HasX = false). Use the named helpers below for clarity.
func mkWildcardCluster(cluster datatype.ClusterID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{
		Cluster:    cluster,
		HasCluster: true,
	}
}

func mkFullWildcard() im.ConcreteAttributePath {
	return im.ConcreteAttributePath{}
}

// reporterCall captures one Reporter invocation.
type reporterCall struct {
	sub   *subscription.Subscription
	paths []im.ConcreteAttributePath
}

// chanReporter returns an AttrsHook that sends to ch (buffered).
func chanReporter(ch chan reporterCall) subscription.AttrsHook {
	return func(_ context.Context, sub *subscription.Subscription, paths []im.ConcreteAttributePath) {
		ch <- reporterCall{sub: sub, paths: paths}
	}
}

// defaultArgs returns SubscribeArgs with sensible defaults.
func defaultArgs() subscription.SubscribeArgs {
	return subscription.SubscribeArgs{
		FabricIndex:        1,
		PeerNodeID:         0xDEAD,
		SessionID:          1,
		MinIntervalFloor:   1,
		MaxIntervalCeiling: 60,
		AttributePaths:     []im.ConcreteAttributePath{mkPath(1, 0x0006, 0x0000)},
	}
}

// newManager builds a manager whose attribute reports go to reporter
// ([subscription.ReportHooks]) or — reporter nil — that discards its
// reports ([subscription.DiscardReports]).
func newManager(cfg subscription.Config, reporter subscription.AttrsHook) *subscription.Manager {
	if reporter == nil {
		m := subscription.NewManager(cfg, nil)
		m.SetReportSender(subscription.DiscardReports)
		return m
	}
	return subscription.NewHookedManager(cfg, reporter, nil)
}

// ---- NewManager defaults ----

func TestNewManager_ZeroConfig_AppliesDefaults(t *testing.T) {
	t.Parallel()
	// Subscribe with a valid cadence to confirm the manager accepted floor/ceiling defaults.
	m := newManager(subscription.Config{}, nil)
	// The default floor honours the request: a MinIntervalFloor of 0 stays
	// 0, as matter.js ServerSubscription keeps the requested floor.
	args := defaultArgs()
	args.MinIntervalFloor = 0
	args.MaxIntervalCeiling = 60
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe with zeroed MinInterval: %v", err)
	}
	if sub.MinIntervalFloor != 0 {
		t.Errorf("MinIntervalFloor = %d, want the requested 0", sub.MinIntervalFloor)
	}
	// A host floor still lifts it.
	lifted, err := newManager(subscription.Config{MinIntervalFloorSeconds: 1}, nil).Subscribe(args)
	if err != nil || lifted.MinIntervalFloor != 1 {
		t.Errorf("host floor 1: MinIntervalFloor = %v (%v), want 1", lifted, err)
	}
	// Active should be 1.
	if n := m.Active(); n != 1 {
		t.Fatalf("Active() = %d, want 1", n)
	}
}

func TestNewManager_NilLogger_NilReporter(t *testing.T) {
	t.Parallel()
	// Both nil: must not panic on construction or basic operations.
	m := newManager(subscription.Config{}, nil)
	sub, err := m.Subscribe(defaultArgs())
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if sub == nil {
		t.Fatal("Subscribe returned nil sub with nil reporter/logger")
	}
}

// ---- Subscribe success ----

func TestSubscribe_Success_UniqueID_ActiveOne(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)
	sub, err := m.Subscribe(defaultArgs())
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if sub.ID == 0 {
		t.Error("Subscribe returned zero ID")
	}
	if m.Active() != 1 {
		t.Fatalf("Active() = %d, want 1", m.Active())
	}
}

// TestSubscribe_DoesNotEmitImmediateKeepAlive verifies that the engine
// does NOT fire an empty keep-alive ReportData on the very first tick
// after Subscribe(). Before the fix the manager left
// [Subscription.lastReport] at its zero value at admission; the engine's
// 250 ms tick then observed [Subscription.lastReport.IsZero], treated
// it as "heartbeat elapsed", and emitted an empty ReportData. The
// chip-tool subscribe-pump received this 52-byte report before it had
// piggyback-acked the bridge's initial report and dropped it with
// `Dropping message without piggyback ack when we are waiting for an
// ack` — eventually timing out the subscription.
//
// The fix stamps lastReport=now at admission inside [Manager.Subscribe]
// so the very first tick — even one that fires before the bridge's
// follow-up [Subscription.TouchLastReport] — sees a fresh stamp and
// skips the keep-alive path.
func TestSubscribe_DoesNotEmitImmediateKeepAlive(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		calls int
	)
	reporter := func(_ context.Context, _ *subscription.Subscription, _ []im.ConcreteAttributePath) {
		mu.Lock()
		calls++
		mu.Unlock()
	}

	// Tick aggressively (10 ms) so any race-window keep-alive fires
	// quickly. MaxIntervalCeiling=60 s, MinIntervalFloor=1 s — the
	// engine's sendInterval clamps to ~48 s, so a properly-stamped
	// subscription must NOT report in the 100 ms test window.
	m := newManager(subscription.Config{TickInterval: 10 * time.Millisecond}, reporter)
	_, err := m.Subscribe(defaultArgs())
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m.Start(ctx)
	t.Cleanup(m.Stop)

	// Run the engine for ~100 ms — ten ticks. Without the fix every
	// tick saw lastReport.IsZero() and emitted a keep-alive; with the
	// fix no keep-alive fires until the sendInterval (~48 s) elapses.
	time.Sleep(100 * time.Millisecond)

	mu.Lock()
	got := calls
	mu.Unlock()

	if got != 0 {
		t.Errorf("reporter calls = %d, want 0 (no keep-alive should fire in the first 100 ms after Subscribe)", got)
	}
}

func TestSubscribe_MultipleIDs_AreUnique(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)
	seen := make(map[uint32]bool)
	for i := range 5 {
		args := defaultArgs()
		args.SessionID = datatype.SessionID(i + 1) //nolint:gosec // G115: i bounded by loop constant
		sub, err := m.Subscribe(args)
		if err != nil {
			t.Fatalf("Subscribe #%d: %v", i, err)
		}
		if seen[sub.ID] {
			t.Fatalf("Duplicate subscription ID %d", sub.ID)
		}
		seen[sub.ID] = true
	}
}

// ---- Cadence validation ----

func TestSubscribe_MinGtMax_ErrCadenceOutOfRange(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)
	args := defaultArgs()
	args.MinIntervalFloor = 60
	args.MaxIntervalCeiling = 30 // min > max
	_, err := m.Subscribe(args)
	if !errors.Is(err, subscription.ErrCadenceOutOfRange) {
		t.Fatalf("expected ErrCadenceOutOfRange, got %v", err)
	}
}

func TestSubscribe_MinBelowFloor_IsClamped(t *testing.T) {
	t.Parallel()
	cfg := subscription.Config{MinIntervalFloorSeconds: 5}
	m := newManager(cfg, nil)
	args := defaultArgs()
	args.MinIntervalFloor = 2 // below floor
	args.MaxIntervalCeiling = 60
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if sub.MinIntervalFloor != 5 {
		t.Errorf("MinIntervalFloor = %d, want 5 (clamped to cfg floor)", sub.MinIntervalFloor)
	}
}

func TestSubscribe_MaxAboveCeiling_IsCapped(t *testing.T) {
	t.Parallel()
	cfg := subscription.Config{MaxIntervalCeilingSeconds: 120}
	m := newManager(cfg, nil)
	args := defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 9000 // above ceiling
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if sub.MaxIntervalCeiling != 120 {
		t.Errorf("MaxIntervalCeiling = %d, want 120 (capped to cfg ceiling)", sub.MaxIntervalCeiling)
	}
}

// ---- Fabric quota ----

func TestSubscribe_FabricQuotaExceeded(t *testing.T) {
	t.Parallel()
	cfg := subscription.Config{MaxSubscriptionsPerFabric: 2}
	m := newManager(cfg, nil)
	for i := range 2 {
		args := defaultArgs()
		args.SessionID = datatype.SessionID(i + 1) //nolint:gosec // G115: i bounded by loop constant
		if _, err := m.Subscribe(args); err != nil {
			t.Fatalf("Subscribe #%d: %v", i, err)
		}
	}
	args := defaultArgs()
	args.SessionID = 99
	_, err := m.Subscribe(args)
	if !errors.Is(err, subscription.ErrFabricQuotaExceeded) {
		t.Fatalf("expected ErrFabricQuotaExceeded, got %v", err)
	}
}

// TestSubscribe_EvictAtQuotaEndsTheFabricsOldest: a subscription admitted
// with EvictAtQuota at its fabric's quota ends the fabric's oldest
// subscription, terminated, whichever peer holds it, and leaves every other
// fabric's alone — connectedhomeip's eviction from the requesting fabric
// (src/app/InteractionModelEngine.cpp:1358-1367, the oldest :1240-1247 at
// 043d5633); review II, R2-P3-admin-03, owner decision 53.
func TestSubscribe_EvictAtQuotaEndsTheFabricsOldest(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{MaxSubscriptionsPerFabric: 3}, nil)
	var terminated []uint32
	state := subscription.EndFunc(func(sub *subscription.Subscription, forGood bool) {
		if forGood {
			terminated = append(terminated, sub.ID)
		}
	})
	subscribe := func(fabric datatype.FabricIndex, peer uint64, session uint16, evict bool) (*subscription.Subscription, error) {
		args := defaultArgs()
		args.FabricIndex, args.PeerNodeID, args.SessionID, args.EvictAtQuota = fabric, datatype.NodeID(peer), datatype.SessionID(session), evict
		args.State = state
		return m.Subscribe(args)
	}
	other, err := subscribe(2, 0xB001, 50, false)
	if err != nil {
		t.Fatal(err)
	}
	taken := make([]*subscription.Subscription, 0, 3)
	for i := range 3 {
		sub, err := subscribe(1, 0xA0BB, uint16(10+i), false) //nolint:gosec // G115: i bounded by loop constant
		if err != nil {
			t.Fatalf("peer X subscription %d: %v", i+1, err)
		}
		taken = append(taken, sub)
	}
	if _, err := subscribe(1, 0xA001, 99, false); !errors.Is(err, subscription.ErrFabricQuotaExceeded) {
		t.Fatalf("at the quota without EvictAtQuota: %v, want ErrFabricQuotaExceeded", err)
	}
	if _, err := subscribe(1, 0xA001, 99, true); err != nil {
		t.Fatalf("peer Y with EvictAtQuota at its fabric's quota: %v", err)
	}
	if _, err := m.Get(taken[0].ID); !errors.Is(err, subscription.ErrNotFound) {
		t.Errorf("the fabric's oldest subscription is still held (%v)", err)
	}
	for _, sub := range append(taken[1:], other) {
		if _, err := m.Get(sub.ID); err != nil {
			t.Errorf("subscription %d of fabric %d ended: %v", sub.ID, sub.FabricIndex, err)
		}
	}
	if len(terminated) != 1 || terminated[0] != taken[0].ID {
		t.Errorf("terminated %v, want only the oldest %d", terminated, taken[0].ID)
	}
	if got := m.Active(); got != 4 {
		t.Errorf("Active = %d, want 4", got)
	}
}

// ---- Get ----

func TestGet_Hit(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)
	sub, err := m.Subscribe(defaultArgs())
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	got, err := m.Get(sub.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != sub.ID {
		t.Errorf("Get returned ID %d, want %d", got.ID, sub.ID)
	}
}

func TestGet_Miss_ErrNotFound(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)
	_, err := m.Get(0xDEADBEEF)
	if !errors.Is(err, subscription.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// ---- Close ----

func TestClose_Hit_RemovesAndMarksClosed(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)
	sub, err := m.Subscribe(defaultArgs())
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if err := m.Close(sub.ID); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !sub.IsClosed() {
		t.Error("Subscription.IsClosed() = false after Manager.Close")
	}
	if m.Active() != 0 {
		t.Fatalf("Active() = %d, want 0 after Close", m.Active())
	}
}

func TestClose_Miss_ErrNotFound(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)
	err := m.Close(0xCAFE)
	if !errors.Is(err, subscription.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for Close miss, got %v", err)
	}
}

func TestClose_AfterClose_GetMiss(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)
	sub, _ := m.Subscribe(defaultArgs())
	_ = m.Close(sub.ID)
	_, err := m.Get(sub.ID)
	if !errors.Is(err, subscription.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after Close, got %v", err)
	}
}

// ---- CloseSession ----

func TestCloseSession_OnlyAffectsMatchingSession(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)

	// Session 1: two subs.
	args1 := defaultArgs()
	args1.SessionID = 1
	sub1a, _ := m.Subscribe(args1)
	sub1b, _ := m.Subscribe(args1)

	// Session 2: one sub.
	args2 := defaultArgs()
	args2.SessionID = 2
	sub2, _ := m.Subscribe(args2)

	m.CloseSession(1)

	if !sub1a.IsClosed() {
		t.Error("sub1a (session 1) should be closed")
	}
	if !sub1b.IsClosed() {
		t.Error("sub1b (session 1) should be closed")
	}
	if sub2.IsClosed() {
		t.Error("sub2 (session 2) should NOT be closed")
	}
	if m.Active() != 1 {
		t.Fatalf("Active() = %d, want 1 after CloseSession(1)", m.Active())
	}
}

// ---- CloseFabric ----

func TestCloseFabric_OnlyAffectsTargetFabric(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)

	// Fabric 1: two subs.
	args1 := defaultArgs()
	args1.FabricIndex = 1
	args1.SessionID = 1
	f1a, _ := m.Subscribe(args1)
	args1.SessionID = 2
	f1b, _ := m.Subscribe(args1)

	// Fabric 2: one sub.
	args2 := defaultArgs()
	args2.FabricIndex = 2
	args2.SessionID = 3
	f2, _ := m.Subscribe(args2)

	m.CloseFabric(1)

	if !f1a.IsClosed() {
		t.Error("f1a (fabric 1) should be closed")
	}
	if !f1b.IsClosed() {
		t.Error("f1b (fabric 1) should be closed")
	}
	if f2.IsClosed() {
		t.Error("f2 (fabric 2) should NOT be closed")
	}
	if m.Active() != 1 {
		t.Fatalf("Active() = %d, want 1 after CloseFabric(1)", m.Active())
	}
}

// ---- OnAttributeChanged ----

func TestOnAttributeChanged_NoMatchingPath_NoEffect(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	args := defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 60
	args.AttributePaths = []im.ConcreteAttributePath{mkPath(1, 0x0006, 0x0000)}
	_, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	t0 := time.Now()

	// First Tick: lastReport is zero so MaxInterval fires immediately as a
	// keepalive. Drain it so subsequent checks are clean.
	subscriptionseam.Of(m).Tick(ctx, t0)
	for len(ch) > 0 {
		<-ch
	}

	// Changed path does NOT match the subscribed path (endpoint 2, cluster 0x0300).
	m.OnAttributeChanged(mkPath(2, 0x0300, 0x0001))

	// Tick well within MaxIntervalCeiling (60 s): no keepalive, no dirty match.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(2*time.Second))

	if len(ch) != 0 {
		t.Fatalf("got %d reporter calls, want 0 (non-matching path)", len(ch))
	}
}

func TestOnAttributeChanged_MatchingPath_MarksDirty(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	subscribedPath := mkPath(1, 0x0006, 0x0000)
	args := defaultArgs()
	args.AttributePaths = []im.ConcreteAttributePath{subscribedPath}
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	m.OnAttributeChanged(subscribedPath)

	ctx := context.Background()
	t0 := time.Now()
	// First tick: MinInterval hasn't elapsed (lastReport = zero → elapsed immediately).
	subscriptionseam.Of(m).Tick(ctx, t0.Add(2*time.Second))

	select {
	case call := <-ch:
		if call.sub.ID != sub.ID {
			t.Errorf("Reporter called for wrong sub: got ID %d, want %d", call.sub.ID, sub.ID)
		}
		if len(call.paths) == 0 {
			t.Error("Reporter called with no dirty paths, expected at least 1")
		}
	default:
		t.Fatal("Reporter not called after OnAttributeChanged + Tick with elapsed MinInterval")
	}
}

// ---- Wildcard path matching ----

func TestWildcardPath_NoEndpoint_MatchesAllEndpoints(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	// Subscribe with a cluster-only wildcard (no Endpoint constraint).
	args := defaultArgs()
	args.AttributePaths = []im.ConcreteAttributePath{mkWildcardCluster(0x0006)}
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	// Change on endpoint 5, cluster 0x0006 — should match.
	m.OnAttributeChanged(mkPath(5, 0x0006, 0x0000))

	ctx := context.Background()
	subscriptionseam.Of(m).Tick(ctx, time.Now().Add(2*time.Second))

	select {
	case call := <-ch:
		if call.sub.ID != sub.ID {
			t.Errorf("Reporter wrong sub: %d vs %d", call.sub.ID, sub.ID)
		}
	default:
		t.Fatal("Reporter not called for wildcard-endpoint subscription")
	}
}

func TestFullWildcard_MatchesAnyPath(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	args := defaultArgs()
	args.AttributePaths = []im.ConcreteAttributePath{mkFullWildcard()}
	_, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	m.OnAttributeChanged(mkPath(99, 0xFFFF, 0xAAAA))

	ctx := context.Background()
	subscriptionseam.Of(m).Tick(ctx, time.Now().Add(2*time.Second))

	if len(ch) == 0 {
		t.Fatal("Reporter not called for full-wildcard subscription")
	}
}

// ---- Tick: MinInterval not elapsed ----

func TestTick_MinIntervalNotElapsed_DirtyPathsRetained(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	cfg := subscription.Config{MinIntervalFloorSeconds: 5}
	m := newManager(cfg, chanReporter(ch))

	subscribedPath := mkPath(1, 0x0006, 0x0000)
	args := defaultArgs()
	args.MinIntervalFloor = 5
	args.MaxIntervalCeiling = 60
	args.AttributePaths = []im.ConcreteAttributePath{subscribedPath}
	_, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	// First Tick sets lastReport (via keepalive because MaxInterval elapsed on a fresh sub).
	t0 := time.Now()
	subscriptionseam.Of(m).Tick(ctx, t0)
	// Drain the keepalive call if any.
	for len(ch) > 0 {
		<-ch
	}

	// Now mark dirty and tick before MinInterval elapses.
	m.OnAttributeChanged(subscribedPath)
	subscriptionseam.Of(m).Tick(ctx, t0.Add(1*time.Second)) // only 1 s elapsed, floor is 5 s

	if len(ch) != 0 {
		t.Fatalf("Reporter called prematurely: got %d calls, want 0", len(ch))
	}
}

// ---- Tick: MinInterval elapsed ----

func TestTick_MinIntervalElapsed_ReporterCalledWithDirtyPaths(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	subscribedPath := mkPath(1, 0x0006, 0x0000)
	args := defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 60
	args.AttributePaths = []im.ConcreteAttributePath{subscribedPath}
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	t0 := time.Now()

	m.OnAttributeChanged(subscribedPath)
	subscriptionseam.Of(m).Tick(ctx, t0.Add(2*time.Second)) // 2 s > MinIntervalFloor(1 s)

	select {
	case call := <-ch:
		if call.sub.ID != sub.ID {
			t.Errorf("wrong sub: %d vs %d", call.sub.ID, sub.ID)
		}
		if len(call.paths) == 0 {
			t.Error("Reporter called with empty paths")
		}
	default:
		t.Fatal("Reporter not called after MinInterval elapsed")
	}
}

func TestTick_AfterDirtyReport_PendingDirtyEmpty(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	subscribedPath := mkPath(1, 0x0006, 0x0000)
	args := defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 60
	args.AttributePaths = []im.ConcreteAttributePath{subscribedPath}
	_, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	t0 := time.Now()

	m.OnAttributeChanged(subscribedPath)
	subscriptionseam.Of(m).Tick(ctx, t0.Add(2*time.Second))

	// Consume reporter call.
	<-ch

	// Second Tick shortly after: no new dirty paths, MaxInterval not elapsed → no call.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(3*time.Second))
	if len(ch) != 0 {
		t.Fatalf("Reporter called again unexpectedly: %d calls", len(ch))
	}
}

// ---- Tick: MaxInterval keep-alive ----

func TestTick_MaxIntervalElapsed_KeepAlive_NilPaths(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	args := defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 5
	args.AttributePaths = []im.ConcreteAttributePath{mkPath(1, 0x0006, 0x0000)}
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	// Tick far past MaxIntervalCeiling (5 s), no dirty paths.
	subscriptionseam.Of(m).Tick(ctx, time.Now().Add(10*time.Second))

	select {
	case call := <-ch:
		if call.sub.ID != sub.ID {
			t.Errorf("Reporter wrong sub: %d vs %d", call.sub.ID, sub.ID)
		}
		if call.paths != nil {
			t.Errorf("Keep-alive should pass nil paths, got %v", call.paths)
		}
	default:
		t.Fatal("Reporter not called for keep-alive (MaxInterval elapsed)")
	}
}

// ---- Tick: heartbeat sendInterval cadence ----

// TestTick_Heartbeat_FiresAtSendInterval verifies the keep-alive
// gate is the matter.js-style sendInterval formula, NOT a fixed
// hard cap. For min=1, max=10 the formula is
// `max(floor, maxInterval × 0.8) = max(1s, 8s) = 8s`.
// Mirrors matter.js `ServerSubscription#determineSendingIntervals`.
func TestTick_Heartbeat_FiresAtSendInterval(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	args := defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 10 // half=5s under 60s → 0.8×10 = 8 s sendInterval
	args.AttributePaths = []im.ConcreteAttributePath{mkPath(1, 0x0006, 0x0000)}
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	t0 := time.Now()

	// First Tick: subscription was admitted at ~t0 with lastReport
	// already stamped (see [Manager.Subscribe]). No immediate keep-alive
	// — would arrive at chip-tool
	// before the bridge's initial-report-stream completes and trip
	// the MRP "Dropping message without piggyback ack" race.
	subscriptionseam.Of(m).Tick(ctx, t0)
	if len(ch) != 0 {
		t.Errorf("got %d reporter calls at t0, want 0 (lastReport pre-stamped by Subscribe)", len(ch))
	}

	// Tick at +7 s: under 8 s sendInterval → no keep-alive.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(7*time.Second))
	if len(ch) != 0 {
		t.Errorf("got %d reporter calls at t+7s, want 0 (under sendInterval=8s)", len(ch))
	}

	// Tick at +9 s: sendInterval has elapsed → keep-alive must fire.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(9*time.Second))
	select {
	case call := <-ch:
		if call.paths != nil {
			t.Errorf("keep-alive paths = %v, want nil", call.paths)
		}
	default:
		t.Fatal("expected keep-alive at t+9s, sendInterval elapsed")
	}
}

// TestTick_Heartbeat_HonorsMinIntervalFloor verifies the matter.js
// formula's floor clamp: when `0.8 × maxInterval` falls below
// `MinIntervalFloor`, the floor wins. With min=10, max=12 the half
// is 6 s, 0.8× is 9.6 s, both below floor=10 s → sendInterval = 10 s.
func TestTick_Heartbeat_HonorsMinIntervalFloor(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	args := defaultArgs()
	args.MinIntervalFloor = 10
	args.MaxIntervalCeiling = 12 // 0.8×12 = 9.6 s < floor=10 → floor wins
	args.AttributePaths = []im.ConcreteAttributePath{mkPath(1, 0x0006, 0x0000)}
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	t0 := time.Now()

	// Drain initial keep-alive.
	subscriptionseam.Of(m).Tick(ctx, t0)
	for len(ch) > 0 {
		<-ch
	}

	// At +8 s: 8 < floor=10 → no keep-alive.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(8*time.Second))
	if len(ch) != 0 {
		t.Errorf("got %d calls at t+8s, want 0 (under floor=10s)", len(ch))
	}

	// At +11 s: floor has elapsed → keep-alive must fire.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(11*time.Second))
	if len(ch) != 1 {
		t.Errorf("got %d calls at t+11s, want 1 (floor=10s elapsed)", len(ch))
	}
}

// TestTick_Heartbeat_CappedAtMaxIntervalCeiling verifies the
// degenerate path: sub-second / sub-cap MaxInterval (e.g. tests
// that subscribe with max=2) clamps the heartbeat to that
// MaxInterval rather than the 5 s default cap. Without this clamp
// a max=2 subscription would sit silent for 5 s on every gap and
// trigger MaxInterval-based timeouts on the commissioner side.
func TestTick_Heartbeat_CappedAtMaxIntervalCeiling(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	args := defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 2
	args.AttributePaths = []im.ConcreteAttributePath{mkPath(1, 0x0006, 0x0000)}
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	t0 := time.Now()

	// Drain initial.
	subscriptionseam.Of(m).Tick(ctx, t0)
	for len(ch) > 0 {
		<-ch
	}

	// At +1 s: under MaxIntervalCeiling=2 → no keep-alive.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(1*time.Second))
	if len(ch) != 0 {
		t.Errorf("got %d calls at t+1s, want 0 (under maxInterval=2s)", len(ch))
	}

	// At +3 s: maxInterval elapsed → keep-alive.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(3*time.Second))
	if len(ch) != 1 {
		t.Errorf("got %d calls at t+3s, want 1 (maxInterval=2s elapsed)", len(ch))
	}
}

// ---- Tick with nil Reporter ----

func TestTick_NilReporter_NoPanic(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)

	args := defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 5
	_, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	ctx := context.Background()
	// Should not panic even though there is no reporter and MaxInterval elapsed.
	subscriptionseam.Of(m).Tick(ctx, time.Now().Add(10*time.Second))
}

// ---- Tick on closed subscription ----

func TestTick_ClosedSubscription_Skipped(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	subscribedPath := mkPath(1, 0x0006, 0x0000)
	args := defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 5
	args.AttributePaths = []im.ConcreteAttributePath{subscribedPath}
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	// Close through Manager so it is removed from the map.
	_ = m.Close(sub.ID)

	m.OnAttributeChanged(subscribedPath)
	subscriptionseam.Of(m).Tick(context.Background(), time.Now().Add(10*time.Second))

	if len(ch) != 0 {
		t.Fatalf("Reporter called for closed sub: %d calls", len(ch))
	}
}

// ---- Concurrent safety ----

func TestConcurrent_OnAttributeChanged_Tick_Subscribe_Close(t *testing.T) {
	// Not t.Parallel() — the goroutines themselves provide parallelism
	// and this test is designed as a race detector target.
	ch := make(chan reporterCall, 256)
	m := newManager(subscription.Config{MaxSubscriptionsPerFabric: 16}, chanReporter(ch))
	ctx := context.Background()

	var wg sync.WaitGroup
	subscribedPath := mkPath(1, 0x0006, 0x0000)

	// Open 8 subscriptions upfront (under quota) so there are targets.
	subs := make([]*subscription.Subscription, 8)
	for i := range 8 {
		args := defaultArgs()
		args.SessionID = datatype.SessionID(i + 1) //nolint:gosec // G115: i bounded by 8
		sub, err := m.Subscribe(args)
		if err != nil {
			t.Fatalf("pre-populate Subscribe #%d: %v", i, err)
		}
		subs[i] = sub
	}

	// Concurrent OnAttributeChanged.
	for range 4 {
		wg.Go(func() {
			for range 20 {
				m.OnAttributeChanged(subscribedPath)
			}
		})
	}

	// Concurrent Tick.
	for range 4 {
		wg.Go(func() {
			for range 20 {
				subscriptionseam.Of(m).Tick(ctx, time.Now().Add(5*time.Second))
			}
		})
	}

	// Concurrent Subscribe (new fabric to avoid quota).
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			args := defaultArgs()
			args.FabricIndex = datatype.FabricIndex(idx + 2) //nolint:gosec // G115: idx bounded by 4
			args.SessionID = datatype.SessionID(100 + idx)   //nolint:gosec // G115: idx bounded by 4
			_, _ = m.Subscribe(args)
		}(i)
	}

	// Concurrent Close.
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = m.Close(subs[idx].ID)
		}(i)
	}

	wg.Wait()
	// Drain reporter channel to avoid goroutine leak.
	for len(ch) > 0 {
		<-ch
	}
}

// ---- ClosePeer ----

// TestManager_ClosePeer_RemovesMatchingSubs verifies that ClosePeer(fabric,
// peer) removes exactly the subscriptions that match both dimensions and
// leaves non-matching subscriptions intact.
func TestManager_ClosePeer_RemovesMatchingSubs(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)

	// sub1 + sub2: target (fabric=2, peer=0xABCD)
	args1 := defaultArgs()
	args1.FabricIndex = 2
	args1.PeerNodeID = 0xABCD
	args1.SessionID = 1
	sub1, err := m.Subscribe(args1)
	if err != nil {
		t.Fatalf("Subscribe sub1: %v", err)
	}
	args1.SessionID = 2
	sub2, err := m.Subscribe(args1)
	if err != nil {
		t.Fatalf("Subscribe sub2: %v", err)
	}

	// sub3: different fabric
	args3 := defaultArgs()
	args3.FabricIndex = 3
	args3.PeerNodeID = 0xABCD
	args3.SessionID = 3
	sub3, err := m.Subscribe(args3)
	if err != nil {
		t.Fatalf("Subscribe sub3: %v", err)
	}

	// sub4: different peer
	args4 := defaultArgs()
	args4.FabricIndex = 2
	args4.PeerNodeID = 0xBEEF
	args4.SessionID = 4
	sub4, err := m.Subscribe(args4)
	if err != nil {
		t.Fatalf("Subscribe sub4: %v", err)
	}

	if m.Active() != 4 {
		t.Fatalf("Active() = %d before ClosePeer, want 4", m.Active())
	}

	cleared := m.ClosePeer(2, 0xABCD)
	if cleared != 2 {
		t.Errorf("ClosePeer returned %d, want 2", cleared)
	}
	if m.Active() != 2 {
		t.Errorf("Active() = %d after ClosePeer, want 2", m.Active())
	}

	// sub1 and sub2 must be gone and marked closed.
	if _, err := m.Get(sub1.ID); !errors.Is(err, subscription.ErrNotFound) {
		t.Errorf("Get(sub1): expected ErrNotFound, got %v", err)
	}
	if !sub1.IsClosed() {
		t.Error("sub1 should be marked closed after ClosePeer")
	}
	if _, err := m.Get(sub2.ID); !errors.Is(err, subscription.ErrNotFound) {
		t.Errorf("Get(sub2): expected ErrNotFound, got %v", err)
	}
	if !sub2.IsClosed() {
		t.Error("sub2 should be marked closed after ClosePeer")
	}

	// sub3 and sub4 must still resolve.
	if _, err := m.Get(sub3.ID); err != nil {
		t.Errorf("Get(sub3): unexpected error %v (should survive)", err)
	}
	if _, err := m.Get(sub4.ID); err != nil {
		t.Errorf("Get(sub4): unexpected error %v (should survive)", err)
	}
}

// TestManager_ClosePeer_NoMatch_ReturnsZero verifies that ClosePeer returns 0
// and leaves the existing subscription intact when no (fabric, peer) pair matches.
func TestManager_ClosePeer_NoMatch_ReturnsZero(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)

	args := defaultArgs()
	args.FabricIndex = 2
	args.PeerNodeID = 0xABCD
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	cleared := m.ClosePeer(2, 0xCAFE) // different peer
	if cleared != 0 {
		t.Errorf("ClosePeer returned %d, want 0 (no match)", cleared)
	}
	if m.Active() != 1 {
		t.Errorf("Active() = %d, want 1 (sub should survive)", m.Active())
	}
	if sub.IsClosed() {
		t.Error("sub should NOT be closed after a non-matching ClosePeer")
	}
}

// TestManager_ClosePeer_DecrementsFabricQuota verifies that ClosePeer frees
// per-fabric quota so fresh subscribes can succeed after the cleared slots
// are released.
func TestManager_ClosePeer_DecrementsFabricQuota(t *testing.T) {
	t.Parallel()
	cfg := subscription.Config{MaxSubscriptionsPerFabric: 2}
	m := newManager(cfg, nil)

	// Fill fabric=1 to capacity.
	args := defaultArgs()
	args.FabricIndex = 1
	args.PeerNodeID = 0xABCD
	args.SessionID = 1
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe #1: %v", err)
	}
	args.SessionID = 2
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe #2: %v", err)
	}

	// Third subscribe must fail with ErrFabricQuotaExceeded.
	args.SessionID = 3
	_, err := m.Subscribe(args)
	if !errors.Is(err, subscription.ErrFabricQuotaExceeded) {
		t.Fatalf("expected ErrFabricQuotaExceeded, got %v", err)
	}

	// ClosePeer frees both slots.
	cleared := m.ClosePeer(1, 0xABCD)
	if cleared != 2 {
		t.Errorf("ClosePeer returned %d, want 2", cleared)
	}
	if m.Active() != 0 {
		t.Errorf("Active() = %d after ClosePeer, want 0", m.Active())
	}

	// Fresh subscribe under the same fabric must now succeed.
	args.SessionID = 4
	if _, err := m.Subscribe(args); err != nil {
		t.Errorf("Subscribe after ClosePeer: unexpected error %v", err)
	}
}

// ---- MinIntervalFloor enforced for event-triggered reports ----

// TestTick_UrgentEventAndDirty_OneReport verifies that an urgent event and
// a dirty attribute owed inside the MinIntervalFloor window leave together
// when the floor ends: one reporter call, carrying both, and no second
// report a tick or a floor later. matter.js ServerSubscription.ts:543-560
// at effbe2151 (#sendUpdate takes the attribute filter and the events'
// minimum number in one pass). Until review II (W2-conc-04, W2-conc-05)
// the Critical event went out inside the floor and the attribute a floor
// after it.
func TestTick_UrgentEventAndDirty_OneReport(t *testing.T) {
	t.Parallel()
	// Reporter counts how many attribute-report calls arrive.
	var mu sync.Mutex
	reporterCalls := 0
	reporter := func(_ context.Context, _ *subscription.Subscription, paths []im.ConcreteAttributePath) {
		if paths != nil { // ignore keep-alive (nil paths)
			mu.Lock()
			reporterCalls++
			mu.Unlock()
		}
	}

	// EventReporter counts its calls and the paths it took with the events.
	var evMu sync.Mutex
	eventCalls := 0
	var tookPaths []im.ConcreteAttributePath
	eventReporter := subscription.EventsWithPathsHook(func(_ context.Context, _ *subscription.Subscription, _ []im.EventReport, paths []im.ConcreteAttributePath) subscription.ReportOutcome {
		evMu.Lock()
		eventCalls++
		tookPaths = append(tookPaths, paths...)
		evMu.Unlock()
		return subscription.Sent
	})

	m := newManager(subscription.Config{}, reporter)
	subscription.HooksOf(m).SetEventsWithPaths(eventReporter)

	eventPath := im.ConcreteEventPath{
		HasEndpoint: true, Endpoint: 1,
		HasCluster: true, Cluster: 0x0006,
		HasEvent: true, Event: 0x0001,
		IsUrgent: true,
	}
	attrPath := mkPath(1, 0x0006, 0x0000)
	args := defaultArgs()
	args.MinIntervalFloor = 2
	args.MaxIntervalCeiling = 60
	args.AttributePaths = []im.ConcreteAttributePath{attrPath}
	args.EventPaths = []im.ConcreteEventPath{eventPath}
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	ctx := context.Background()
	t0 := time.Now()
	sub.TouchLastReport(t0) // prime lastReport so keepalive doesn't immediately fire

	// Fire a Critical event at t0: in the log first, as the bridge does.
	log := im.NewEventLog()
	m.SetEventSource(log)
	num := log.AppendRecord(im.EventRecord{Priority: im.EventPriorityCritical, Endpoint: 1, Cluster: 0x0006, EventID: 0x0001}).Number
	m.OnEventFired(subscription.EventFiring{
		Path:     eventPath,
		Number:   num,
		Priority: im.EventPriorityCritical,
	})

	// Mark dirty at t0 + 100 ms (within the 2 s floor).
	m.OnAttributeChanged(attrPath)

	counts := func() (events, attrs, took int) {
		mu.Lock()
		defer mu.Unlock()
		evMu.Lock()
		defer evMu.Unlock()
		return eventCalls, reporterCalls, len(tookPaths)
	}

	// Tick at t0 + 100 ms — inside the floor neither leaves.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(100*time.Millisecond))
	if ev, at, _ := counts(); ev != 0 || at != 0 {
		t.Fatalf("inside the floor: eventCalls = %d, reporterCalls = %d, want 0 and 0", ev, at)
	}

	// When the floor has elapsed (t0 + 3 s > 2 s floor), both leave in one report.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(3*time.Second))
	if ev, at, took := counts(); ev != 1 || at != 0 || took != 1 {
		t.Fatalf("after the floor: eventCalls = %d, reporterCalls = %d, paths taken = %d; want one event report carrying the 1 path", ev, at, took)
	}

	// Nothing is left for a report of its own, a tick or a floor later.
	subscriptionseam.Of(m).Tick(ctx, t0.Add(3*time.Second+250*time.Millisecond))
	subscriptionseam.Of(m).Tick(ctx, t0.Add(6*time.Second))
	if ev, at, _ := counts(); ev != 1 || at != 0 {
		t.Fatalf("later: eventCalls = %d, reporterCalls = %d, want still 1 and 0", ev, at)
	}
}

// ---- MinIntervalFloor > MaxIntervalCeiling not re-validated post-clamp ----

// TestSubscribe_PostClampInversion_ErrCadenceInvertedAfterClamp verifies
// both sides of the post-clamp check. The manager's ceiling cap never takes
// the ceiling below the subscriber's floor: a min=10, max=30 request against
// a cfg.MaxIntervalCeiling=5 manager is accepted with max=10, as matter.js
// raises MaxInterval back to the floor after its publisher cap
// (packages/node/src/node/server/ServerSubscription.ts:327-346 at effbe2151).
// The manager's own floor above the capped ceiling still inverts the
// cadence and is refused with ErrCadenceInvertedAfterClamp.
func TestSubscribe_PostClampInversion_ErrCadenceInvertedAfterClamp(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{MaxIntervalCeilingSeconds: 5}, nil)
	args := defaultArgs()
	args.MinIntervalFloor = 10
	args.MaxIntervalCeiling = 30
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("floor above the cap: %v", err)
	}
	if sub.MaxIntervalCeiling != 10 || sub.MinIntervalFloor != 10 {
		t.Fatalf("negotiated min=%d max=%d, want 10 and 10", sub.MinIntervalFloor, sub.MaxIntervalCeiling)
	}

	m2 := newManager(subscription.Config{MaxIntervalCeilingSeconds: 5, MinIntervalFloorSeconds: 8}, nil)
	args = defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 30
	if _, err := m2.Subscribe(args); !errors.Is(err, subscription.ErrCadenceInvertedAfterClamp) {
		t.Fatalf("manager floor above the capped ceiling: %v, want ErrCadenceInvertedAfterClamp", err)
	}
}

// TestSubscribe_PostClampNoInversion_Succeeds verifies that a request that is
// valid both before and after clamping succeeds — ensuring the post-clamp check
// does not reject legitimate subscriptions.
func TestSubscribe_PostClampNoInversion_Succeeds(t *testing.T) {
	t.Parallel()
	cfg := subscription.Config{MaxIntervalCeilingSeconds: 30}
	m := newManager(cfg, nil)

	args := defaultArgs()
	args.MinIntervalFloor = 5
	args.MaxIntervalCeiling = 60 // capped to 30 → post-clamp min=5 ≤ max=30

	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: unexpected error %v (post-clamp should be valid)", err)
	}
	if sub.MaxIntervalCeiling != 30 {
		t.Errorf("MaxIntervalCeiling = %d, want 30 (capped)", sub.MaxIntervalCeiling)
	}
}

// ---- Start / Stop lifecycle ----

// TestStartStop_Idempotent starts the engine twice and stops it twice:
// both Stops return once the engine has drained, with the context still
// live, so it is Stop that ends the tick loop (review II,
// R2-P5-tassert-05).
func TestStartStop_Idempotent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := newManager(subscription.Config{}, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		m.Start(ctx)
		m.Start(ctx)
		stopped := make(chan struct{})
		go func() {
			m.Stop()
			m.Stop()
			close(stopped)
		}()
		synctest.Wait()
		select {
		case <-stopped:
		default:
			cancel() // let the bubble drain before failing
			t.Fatal("Stop did not return while the engine's context was live")
		}
	})
}

func TestStart_ContextCancel_RunGoroutineEnds(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{TickInterval: 10 * time.Millisecond}, nil)
	ctx, cancel := context.WithCancel(context.Background())

	m.Start(ctx)
	cancel() // signal goroutine to stop via ctx.Done()
	// Stop waits for the goroutine to drain; must return in finite time.
	done := make(chan struct{})
	go func() {
		m.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop() did not return within 2 s after ctx cancel")
	}
}

func TestStart_TickLoop_ReporterFires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ch := make(chan reporterCall, 8)
		const tick = 10 * time.Millisecond
		m := newManager(subscription.Config{
			TickInterval:              tick,
			MaxIntervalCeilingSeconds: 1,
			MinIntervalFloorSeconds:   1,
		}, chanReporter(ch))

		args := defaultArgs()
		args.MinIntervalFloor = 1
		args.MaxIntervalCeiling = 1
		if _, err := m.Subscribe(args); err != nil {
			t.Fatalf("Subscribe: %v", err)
		}

		m.Start(context.Background())
		defer m.Stop()

		// MaxIntervalCeiling = 1 s is granted as 2 s, matter.js's minimum
		// interval, and the heartbeat cadence is not below it either
		// (review II, R2-P4-imread-11): the engine reports once
		// now-lastReport >= 2 s from the admission stamp. The tick one
		// interval before the deadline must stay silent, the tick at the
		// deadline must fire.
		time.Sleep(2*time.Second - tick)
		synctest.Wait()
		select {
		case <-ch:
			t.Fatal("Reporter called before the heartbeat deadline")
		default:
		}
		time.Sleep(tick)
		synctest.Wait()
		select {
		case <-ch:
		default:
			t.Fatal("Reporter not called by the Start tick loop at the heartbeat deadline")
		}
	})
}

// ---- CloseEndpoint ----

// TestCloseSession_ClosesMatchingSessionSubscription verifies that
// CloseSession tears down subscriptions on the given session.
// This is the mechanism used by the KeepSubscriptions=false PASE path.
func TestCloseSession_ClosesMatchingSessionSubscription(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)

	// Two subscriptions on different sessions.
	args1 := defaultArgs()
	args1.SessionID = 100
	args1.FabricIndex = 0 // PASE
	sub1, err := m.Subscribe(args1)
	if err != nil {
		t.Fatalf("Subscribe sub1: %v", err)
	}

	args2 := defaultArgs()
	args2.SessionID = 200
	args2.FabricIndex = 0
	args2.PeerNodeID = 0xBEEF
	sub2, err := m.Subscribe(args2)
	if err != nil {
		t.Fatalf("Subscribe sub2: %v", err)
	}

	// Close session 100: only sub1 must be torn down.
	m.CloseSession(100)
	if !sub1.IsClosed() {
		t.Error("sub1 (session=100) should be closed after CloseSession(100)")
	}
	if sub2.IsClosed() {
		t.Error("sub2 (session=200) must survive CloseSession(100)")
	}
	if m.Active() != 1 {
		t.Errorf("Active() = %d, want 1", m.Active())
	}
}

// TestSubjectHasActiveSubscription verifies the diagnostic helper that
// reports whether a (fabric, peer) pair holds any active subscription.
func TestSubjectHasActiveSubscription(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{MaxSubscriptionsPerFabric: 4}, nil)

	if m.SubjectHasActiveSubscription(1, 0xABCD) {
		t.Fatal("no subscriptions yet — must return false")
	}

	args := defaultArgs()
	args.FabricIndex = 1
	args.PeerNodeID = 0xABCD
	_, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	if !m.SubjectHasActiveSubscription(1, 0xABCD) {
		t.Error("should have active subscription for (fabric=1, peer=0xABCD)")
	}
	if m.SubjectHasActiveSubscription(1, 0x0000) {
		t.Error("different peer should have no subscription")
	}
	if m.SubjectHasActiveSubscription(2, 0xABCD) {
		t.Error("different fabric should have no subscription")
	}
}

// TestCloseFabricExcept_PreservesExceptSession verifies that
// CloseFabricExcept closes every subscription on the target fabric whose
// SessionID != exceptSessionID while leaving the excepted subscription
// alive. The per-fabric counter must reflect the surviving subscription
// (count==1), not 0. This mirrors the UpdateNOC invariant: the invoking
// session's subscriptions must stay alive so the NOCResponse reaches the
// wire before the commissioner re-CASEs.
func TestCloseFabricExcept_PreservesExceptSession(t *testing.T) {
	t.Parallel()
	cfg := subscription.Config{MaxSubscriptionsPerFabric: 4}
	m := newManager(cfg, nil)

	// Two fabric-1 subscriptions on different sessions.
	args10 := defaultArgs()
	args10.FabricIndex = 1
	args10.SessionID = 10
	sub10, err := m.Subscribe(args10)
	if err != nil {
		t.Fatalf("Subscribe sub10: %v", err)
	}
	args20 := defaultArgs()
	args20.FabricIndex = 1
	args20.SessionID = 20
	args20.PeerNodeID = 0xBEEF
	sub20, err := m.Subscribe(args20)
	if err != nil {
		t.Fatalf("Subscribe sub20: %v", err)
	}

	// One fabric-2 subscription — must survive regardless.
	args2 := defaultArgs()
	args2.FabricIndex = 2
	args2.SessionID = 30
	args2.PeerNodeID = 0xCAFE
	subF2, err := m.Subscribe(args2)
	if err != nil {
		t.Fatalf("Subscribe subF2: %v", err)
	}

	// Preserve sub20 (session=20); close sub10.
	m.CloseFabricExcept(1, 20)

	// sub10 (session=10) must be closed and unreachable.
	if !sub10.IsClosed() {
		t.Error("sub10 (session=10) must be closed after CloseFabricExcept(1,20)")
	}
	if _, err := m.Get(sub10.ID); !errors.Is(err, subscription.ErrNotFound) {
		t.Errorf("Get(sub10): expected ErrNotFound, got %v", err)
	}

	// sub20 (session=20) must survive and still be findable.
	if sub20.IsClosed() {
		t.Error("sub20 (session=20, excepted) must NOT be closed")
	}
	if _, err := m.Get(sub20.ID); err != nil {
		t.Errorf("Get(sub20): expected hit, got %v", err)
	}

	// Fabric-2 subscription must be untouched.
	if subF2.IsClosed() {
		t.Error("subF2 (fabric=2) must NOT be closed")
	}
	if _, err := m.Get(subF2.ID); err != nil {
		t.Errorf("Get(subF2): expected hit, got %v", err)
	}

	// Total active must be 2 (sub20 + subF2).
	if m.Active() != 2 {
		t.Fatalf("Active() = %d, want 2 (sub20 + subF2)", m.Active())
	}

	// Fabric-1 still has one surviving subscription — a fresh subscribe under
	// the same fabric must succeed (quota allows it), proving the per-fabric
	// counter was decremented for the closed sub only.
	argsNew := defaultArgs()
	argsNew.FabricIndex = 1
	argsNew.SessionID = 20
	argsNew.PeerNodeID = 0xAAAA
	if _, err := m.Subscribe(argsNew); err != nil {
		t.Errorf("Subscribe after CloseFabricExcept: unexpected error %v (per-fabric counter must reflect 1 remaining)", err)
	}
}

// TestCloseFabricExcept_ZeroExcept_ClosesAll verifies that
// exceptSessionID==0 terminates every subscription on the fabric because
// no subscription carries SessionID==0.
func TestCloseFabricExcept_ZeroExcept_ClosesAll(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{}, nil)

	args1 := defaultArgs()
	args1.FabricIndex = 1
	args1.SessionID = 10
	sub1, _ := m.Subscribe(args1)

	args2 := defaultArgs()
	args2.FabricIndex = 1
	args2.SessionID = 20
	args2.PeerNodeID = 0xBEEF
	sub2, _ := m.Subscribe(args2)

	argsF2 := defaultArgs()
	argsF2.FabricIndex = 2
	argsF2.SessionID = 30
	argsF2.PeerNodeID = 0xCAFE
	subF2, _ := m.Subscribe(argsF2)

	m.CloseFabricExcept(1, 0) // 0 matches nothing

	if !sub1.IsClosed() {
		t.Error("sub1 must be closed (exceptSessionID=0 matches nothing)")
	}
	if !sub2.IsClosed() {
		t.Error("sub2 must be closed (exceptSessionID=0 matches nothing)")
	}
	if subF2.IsClosed() {
		t.Error("subF2 (fabric=2) must survive")
	}
	if m.Active() != 1 {
		t.Fatalf("Active() = %d, want 1 (only subF2 survives)", m.Active())
	}
}

// TestFabricHasAtLeastOneActiveSubscription verifies the diagnostic
// helper that reports whether a fabric holds any active subscription.
func TestFabricHasAtLeastOneActiveSubscription(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{MaxSubscriptionsPerFabric: 4}, nil)

	if m.FabricHasAtLeastOneActiveSubscription(1) {
		t.Fatal("no subscriptions yet — must return false")
	}

	args := defaultArgs()
	args.FabricIndex = 1
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	if !m.FabricHasAtLeastOneActiveSubscription(1) {
		t.Error("fabric 1 should have at least one subscription")
	}
	if m.FabricHasAtLeastOneActiveSubscription(2) {
		t.Error("fabric 2 should have no subscription")
	}

	// After closing, fabric should report no active subscription.
	_ = m.Close(sub.ID)
	if m.FabricHasAtLeastOneActiveSubscription(1) {
		t.Error("after Close, fabric 1 should have no subscription")
	}
}

// TestPrimingSubscriptionStaysSilent pins the priming state: a
// subscription admitted with Priming gets no keep-alive and no change
// report — however long its priming report takes — until EndPriming;
// changes marked meanwhile go out after it. matter.js activates a
// subscription only once its initial report completed. Found by the CHIP
// Python harness (TC-IDM-4.3): a keep-alive sent during a 37-chunk priming
// report was answered INVALID_SUBSCRIPTION and ended the subscription.
func TestPrimingSubscriptionStaysSilent(t *testing.T) {
	t.Parallel()
	var reports int
	m := subscription.NewHookedManager(subscription.Config{}, func(context.Context, *subscription.Subscription, []im.ConcreteAttributePath) { reports++ }, nil)
	path := im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x28, Attribute: 5, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	sub, err := m.Subscribe(subscription.SubscribeArgs{PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 3, AttributePaths: []im.ConcreteAttributePath{path}, Priming: true})
	if err != nil {
		t.Fatal(err)
	}
	m.OnAttributeChanged(path)
	now := time.Now()
	subscriptionseam.Of(m).Tick(context.Background(), now.Add(10*time.Second))
	if reports != 0 {
		t.Fatalf("%d reports while priming, want none", reports)
	}
	sub.EndPriming(now.Add(10 * time.Second))
	subscriptionseam.Of(m).Tick(context.Background(), now.Add(12*time.Second))
	if reports != 1 {
		t.Errorf("%d reports after EndPriming, want the queued change", reports)
	}
}

// TestStart_SlowReportDoesNotStallOthers pins the per-subscription report
// independence of matter.js ServerSubscription (#triggerSendUpdate /
// #currentUpdatePromise): while one subscription's report is held on the
// wire, another subscription's changes still go out, and the held one is
// not re-entered — its newer change waits until its report completes.
func TestStart_SlowReportDoesNotStallOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const tick = 10 * time.Millisecond
		release := make(chan struct{})
		calls := make(chan uint32, 16)
		var slowID uint32
		var mu sync.Mutex
		reporter := func(_ context.Context, sub *subscription.Subscription, paths []im.ConcreteAttributePath) {
			if len(paths) == 0 {
				return
			}
			calls <- sub.ID
			mu.Lock()
			slow := sub.ID == slowID
			mu.Unlock()
			if slow {
				<-release
			}
		}
		m := newManager(subscription.Config{TickInterval: tick, MinIntervalFloorSeconds: 1}, reporter)
		slowArgs := defaultArgs()
		slowArgs.AttributePaths = []im.ConcreteAttributePath{mkPath(1, 6, 0)}
		slowSub, err := m.Subscribe(slowArgs)
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		slowID = slowSub.ID
		mu.Unlock()
		fastArgs := defaultArgs()
		fastArgs.SessionID = 2
		fastArgs.AttributePaths = []im.ConcreteAttributePath{mkPath(2, 6, 0)}
		fastSub, err := m.Subscribe(fastArgs)
		if err != nil {
			t.Fatal(err)
		}
		m.Start(context.Background())
		defer m.Stop()

		time.Sleep(2 * time.Second)
		m.OnAttributeChanged(mkPath(1, 6, 0))
		time.Sleep(2 * tick)
		synctest.Wait()
		if got := <-calls; got != slowSub.ID {
			t.Fatalf("first report for %d, want the slow subscription %d", got, slowSub.ID)
		}
		// The slow report is held; the other subscription still reports.
		m.OnAttributeChanged(mkPath(2, 6, 0))
		m.OnAttributeChanged(mkPath(1, 6, 0))
		time.Sleep(2 * time.Second)
		synctest.Wait()
		select {
		case got := <-calls:
			if got != fastSub.ID {
				t.Fatalf("report for %d while the slow one is held, want %d (and no re-entry)", got, fastSub.ID)
			}
		default:
			t.Fatal("a held report stalled another subscription's report")
		}
		select {
		case got := <-calls:
			t.Fatalf("unexpected report for %d while the slow one is held", got)
		default:
		}
		close(release)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		select {
		case got := <-calls:
			if got != slowSub.ID {
				t.Fatalf("after release: report for %d, want the queued slow change", got)
			}
		default:
			t.Fatal("the change queued behind the held report never went out")
		}
	})
}

// TestOnAttributeChanged_ChangesOmittedNeverReports: a change to an
// attribute with matter.js's "C" (changesOmitted) quality — GroupKeyMap here
// — reaches no subscriber, while a change to an ordinary attribute of the
// same cluster does (TC-ACE-1.6 step 33).
func TestOnAttributeChanged_ChangesOmittedNeverReports(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{}, chanReporter(ch))

	args := defaultArgs()
	args.MinIntervalFloor = 1
	args.MaxIntervalCeiling = 60
	args.AttributePaths = []im.ConcreteAttributePath{mkPath(0, 0x003F, 0x0000), mkPath(0, 0x003F, 0x0001)}
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	ctx := context.Background()
	t0 := time.Now()
	subscriptionseam.Of(m).Tick(ctx, t0)
	for len(ch) > 0 {
		<-ch
	}

	m.OnAttributeChanged(mkPath(0, 0x003F, 0x0000)) // GroupKeyMap "N C"
	subscriptionseam.Of(m).Tick(ctx, t0.Add(2*time.Second))
	if len(ch) != 0 {
		t.Fatalf("got %d reports after a GroupKeyMap change, want none (changesOmitted)", len(ch))
	}

	m.OnAttributeChanged(mkPath(0, 0x003F, 0x0001)) // GroupTable, no C
	subscriptionseam.Of(m).Tick(ctx, t0.Add(4*time.Second))
	if len(ch) != 1 {
		t.Fatalf("got %d reports after a GroupTable change, want 1", len(ch))
	}
}

// TestZeroFloorReportsAChangeRightAfterAReport pins the report timing
// TC-CC-2.2 depends on: a subscription that requests MinIntervalFloor 0
// reports a change made 150 ms after its previous report on the next
// tick, not a second later. matter.js ServerSubscription
// #prepareDataUpdate holds a report only until lastUpdateTime + the
// requested minIntervalFloor, then sends 50 ms later; the module's
// default once lifted every floor to 1 s, so a RemainingTime reported at
// a command's time went out up to 1.25 s late and read 12 tenths short.
func TestZeroFloorReportsAChangeRightAfterAReport(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var reports [][]im.ConcreteAttributePath
	m := newManager(subscription.Config{}, func(_ context.Context, _ *subscription.Subscription, paths []im.ConcreteAttributePath) {
		mu.Lock()
		reports = append(reports, paths)
		mu.Unlock()
	})
	args := defaultArgs()
	args.MinIntervalFloor = 0
	if _, err := m.Subscribe(args); err != nil {
		t.Fatal(err)
	}
	p := args.AttributePaths[0]
	start := time.Now()
	m.OnAttributeChanged(p)
	subscriptionseam.Of(m).Tick(context.Background(), start.Add(250*time.Millisecond)) // the previous report
	m.OnAttributeChanged(p)                                                            // a change 150 ms later
	subscriptionseam.Of(m).Tick(context.Background(), start.Add(500*time.Millisecond)) // the next tick
	mu.Lock()
	defer mu.Unlock()
	if len(reports) != 2 {
		t.Fatalf("%d reports within 500 ms, want 2: a requested floor of 0 must not hold the second", len(reports))
	}

	// A floor the subscriber asked for still holds it.
	held := newManager(subscription.Config{}, func(context.Context, *subscription.Subscription, []im.ConcreteAttributePath) {
		t.Error("a report inside the requested 1 s floor")
	})
	args.MinIntervalFloor = 1
	if _, err := held.Subscribe(args); err != nil {
		t.Fatal(err)
	}
	held.OnAttributeChanged(p)
	subscriptionseam.Of(held).Tick(context.Background(), time.Now().Add(250*time.Millisecond))
}

// TestDeferReports ports matter.js packages/node/test/node/DelayReportDataTest.ts:
// a DelayReportData holds the next report by its delay; a running
// deferral is only shortened; none outlasts the send interval; a
// subscription that selects none of the endpoints is not held. An urgent
// event is held as an attribute change is
// (TestEventReportParityMatterJS).
func TestDeferReports(t *testing.T) {
	t.Parallel()
	p := defaultArgs().AttributePaths[0]

	run := func(name string, defer1 func(sub *subscription.Subscription, start time.Time), want time.Duration) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var reports []time.Duration
			var start time.Time
			var mu sync.Mutex
			var now time.Duration
			m := newManager(subscription.Config{}, func(context.Context, *subscription.Subscription, []im.ConcreteAttributePath) {
				mu.Lock()
				reports = append(reports, now)
				mu.Unlock()
			})
			args := defaultArgs()
			args.MinIntervalFloor = 0
			args.MaxIntervalCeiling = 10
			sub, err := m.Subscribe(args)
			if err != nil {
				t.Fatal(err)
			}
			start = time.Now()
			sub.TouchLastReport(start)
			defer1(sub, start)
			m.OnAttributeChanged(p)
			for d := time.Duration(0); d <= 10*time.Second; d += 50 * time.Millisecond {
				mu.Lock()
				now = d
				mu.Unlock()
				subscriptionseam.Of(m).Tick(context.Background(), start.Add(d))
				mu.Lock()
				n := len(reports)
				mu.Unlock()
				if n > 0 {
					break
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(reports) == 0 || reports[0] != want {
				t.Errorf("first report at %v, want %v", reports, want)
			}
		})
	}
	run("defers by DelayMinMs", func(sub *subscription.Subscription, start time.Time) {
		sub.DeferReports(start, time.Second)
	}, time.Second)
	run("keeps a deferral that ends earlier", func(sub *subscription.Subscription, start time.Time) {
		sub.DeferReports(start, 2*time.Second)
		sub.DeferReports(start.Add(500*time.Millisecond), 5*time.Second)
	}, 2*time.Second)
	run("shortens a deferral that ends later", func(sub *subscription.Subscription, start time.Time) {
		sub.DeferReports(start, 5*time.Second)
		sub.DeferReports(start.Add(time.Second), time.Second)
	}, 2*time.Second)
	run("never past the send interval", func(sub *subscription.Subscription, start time.Time) {
		sub.DeferReports(start, time.Minute)
	}, 8*time.Second-50*time.Millisecond)
	run("no deferral", func(*subscription.Subscription, time.Time) {}, 0)

	// Manager.DeferReports holds only the subscriptions that select an
	// endpoint of the invoke.
	var mu sync.Mutex
	n := 0
	m := newManager(subscription.Config{}, func(context.Context, *subscription.Subscription, []im.ConcreteAttributePath) {
		mu.Lock()
		n++
		mu.Unlock()
	})
	args := defaultArgs()
	args.MinIntervalFloor = 0
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	sub.TouchLastReport(start)
	m.DeferReports(map[datatype.EndpointNumber]bool{9: true}, time.Hour) // endpoint 1 is not selected
	m.OnAttributeChanged(p)
	subscriptionseam.Of(m).Tick(context.Background(), start.Add(100*time.Millisecond))
	m.DeferReports(map[datatype.EndpointNumber]bool{1: true}, time.Hour)
	m.OnAttributeChanged(p)
	subscriptionseam.Of(m).Tick(context.Background(), start.Add(200*time.Millisecond))
	mu.Lock()
	defer mu.Unlock()
	if n != 1 {
		t.Errorf("%d reports, want 1: the other endpoint's deferral must not hold it, its own must", n)
	}
}
