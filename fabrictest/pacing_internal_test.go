// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/inflight"
)

// recordingTB is a testing.TB that keeps what Logf logs.
type recordingTB struct {
	testing.TB
	logs atomic.Int64
}

func (r *recordingTB) Logf(string, ...any) { r.logs.Add(1) }

func pacingCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// TestStep: Step fires the timers due within its step, and only after the
// site is quiet; without a fake clock it fails.
func TestStep(t *testing.T) {
	t.Parallel()
	site := NewSite(t, Options{Logger: slog.New(slog.DiscardHandler)})
	var fired atomic.Int64
	site.Fake().AfterFunc(time.Second, func() { fired.Add(1) })
	site.Fake().AfterFunc(3*time.Second, func() { fired.Add(1) })
	if err := site.Step(pacingCtx(t), 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if fired.Load() != 1 {
		t.Fatalf("fired %d timers in a 2 s step, want 1", fired.Load())
	}
	wall := NewSite(t, Options{Logger: slog.New(slog.DiscardHandler), Clock: clock.System{}})
	if err := wall.Step(pacingCtx(t), time.Second); err == nil {
		t.Fatal("Step on a wall-clock site did not fail")
	}
}

// TestCountedWorkHoldsTheClock: work a host counts holds Settle until it
// is finished; work that stands with nothing moving holds it for idleBudget
// in an idle process, for holdBudget at most, is logged and no longer holds
// it, until more is counted.
func TestCountedWorkHoldsTheClock(t *testing.T) {
	t.Parallel()
	rec := &recordingTB{TB: t}
	site := NewSite(rec, Options{Logger: slog.New(slog.DiscardHandler)})
	g := site.newGroup("device 9")
	if inflight.Of(site.hostClock(g)) != g {
		t.Fatal("a host's clock does not carry its group")
	}
	g.Enter(inflight.UDPDatagrams)
	go func() {
		time.Sleep(50 * time.Millisecond)
		g.Leave(inflight.UDPDatagrams)
	}()
	start := time.Now()
	if err := site.Settle(pacingCtx(t)); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Fatal("Settle returned while the work was in hand")
	}
	if rec.logs.Load() != 0 {
		t.Fatal("finished work was logged as abandoned")
	}

	g.Enter(inflight.DeviceCallbacks)
	start = time.Now()
	if err := site.Settle(pacingCtx(t)); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < idleBudget || rec.logs.Load() != 1 {
		t.Fatalf("stuck work: Settle after %v, %d logs; want the hold budget and one log", time.Since(start), rec.logs.Load())
	}
	start = time.Now()
	if err := site.Settle(pacingCtx(t)); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) >= holdBudget {
		t.Fatal("abandoned work held the clock again")
	}
	if !strings.Contains(site.inflightString(), "device 9") {
		t.Fatalf("in flight %q does not name the host", site.inflightString())
	}
	g.Leave(inflight.DeviceCallbacks)
	if site.inflightString() != "" {
		t.Fatalf("in flight %q after the work ended", site.inflightString())
	}
}

// TestWaitNamesTheWorkInHand: a wait that runs out names what the hosts
// still hold.
func TestWaitNamesTheWorkInHand(t *testing.T) {
	t.Parallel()
	site := NewSite(t, Options{Logger: slog.New(slog.DiscardHandler), Wait: 20 * time.Millisecond})
	g := site.newGroup("controller 3")
	g.Enter(inflight.ExchangeDelivered)
	defer g.Leave(inflight.ExchangeDelivered)
	err := site.Settle(context.Background())
	if !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "controller 3") {
		t.Fatalf("Settle: %v, want ErrWaited naming controller 3", err)
	}
}

// TestDrainHoldsTheClock: drain counts a node.stop in its own group while
// it waits — an outer wait sees it as work — and returns once the other
// work is done.
func TestDrainHoldsTheClock(t *testing.T) {
	t.Parallel()
	site := NewSite(t, Options{Logger: slog.New(slog.DiscardHandler)})
	own, other := site.newGroup("device 1"), site.newGroup("controller 2")
	other.Enter(inflight.UDPDatagrams)
	done := make(chan error, 1)
	go func() { done <- site.drain(pacingCtx(t), own) }()
	deadline := time.Now().Add(10 * time.Second)
	for own.Snapshot()[inflight.NodeStop] != 1 {
		if time.Now().After(deadline) {
			t.Fatal("drain counted nothing in its own group")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("drain returned with work in hand: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	other.Leave(inflight.UDPDatagrams)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if own.Busy() {
		t.Fatal("drain left its count behind")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := site.drain(ctx, own); !errors.Is(err, context.Canceled) {
		t.Fatalf("drain on a cancelled context: %v", err)
	}
	short := NewSite(t, Options{Logger: slog.New(slog.DiscardHandler), Wait: time.Millisecond})
	if err := short.drain(context.Background(), short.newGroup("x")); err != nil && !errors.Is(err, ErrWaited) {
		t.Fatalf("drain with a short wait: %v", err)
	}
}

// TestBuildHoldsTheClockPastTheBudget: a node.build holds Settle until it
// ends, past holdBudget, and is not abandoned — a node's construction
// waits on no clock and under -race on a loaded machine outlasts the
// budget (the TestLiveSustainedSurvivesRestart failure, brief CG).
func TestBuildHoldsTheClockPastTheBudget(t *testing.T) {
	t.Parallel()
	rec := &recordingTB{TB: t}
	site := NewSite(rec, Options{Logger: slog.New(slog.DiscardHandler)})
	g := site.newGroup("device 4")
	g.Enter(inflight.NodeBuild)
	var ended atomic.Bool
	go func() {
		time.Sleep(holdBudget + 200*time.Millisecond)
		ended.Store(true)
		g.Leave(inflight.NodeBuild)
	}()
	if err := site.Settle(pacingCtx(t)); err != nil {
		t.Fatal(err)
	}
	if !ended.Load() || rec.logs.Load() != 0 {
		t.Fatalf("Settle returned with the build in hand (ended %v, %d logs)", ended.Load(), rec.logs.Load())
	}
	own := site.newGroup("device 5")
	g.Enter(inflight.NodeBuild)
	ended.Store(false)
	go func() {
		time.Sleep(holdBudget + 200*time.Millisecond)
		ended.Store(true)
		g.Leave(inflight.NodeBuild)
	}()
	if err := site.drain(pacingCtx(t), own); err != nil {
		t.Fatal(err)
	}
	if !ended.Load() {
		t.Fatal("drain returned with another host's build in hand")
	}
}

// TestAFarStepWaitsForAWorkingGoroutine: while a goroutine of the process
// works, a step to a far deadline waits longer than one to a near deadline,
// so what the goroutine arms meanwhile fires first; an idle process steps to
// the far one at once.
func TestAFarStepWaitsForAWorkingGoroutine(t *testing.T) { //nolint:paralleltest // it reads the process's goroutine states, which another test's work would change
	site := NewSite(t, Options{Logger: slog.New(slog.DiscardHandler)})
	const far = time.Minute // a grace of 12 s
	start := site.Fake().Now()
	reached := func(at time.Duration) func() bool {
		return func() bool { return site.Fake().Now().Sub(start) >= at }
	}
	site.Fake().AfterFunc(far, func() {})
	near := make(chan time.Duration, 1)
	go func() {
		for began := time.Now(); time.Since(began) < 4*busyGrace; { //nolint:revive // it works
		}
		site.Fake().AfterFunc(time.Second, func() { near <- site.Fake().Now().Sub(start) })
	}()
	began := time.Now()
	if err := site.Eventually(pacingCtx(t), "the far deadline", reached(far)); err != nil {
		t.Fatal(err)
	}
	select {
	case at := <-near:
		if at != time.Second {
			t.Errorf("the working goroutine's timer of 1 s fired at %v", at)
		}
	default:
		t.Error("the site stepped past the working goroutine to the far deadline")
	}
	if d := time.Since(began); d >= far/busyRate {
		t.Errorf("the idle process waited %v for the far step", d)
	}
}

// TestStoreCallsAndUnreadTimersHoldTheClock: a transaction on a controller's
// store holds the site's clock past holdBudget, without a log line; so does a
// timer whose time nobody received, up to the budget.
func TestStoreCallsAndUnreadTimersHoldTheClock(t *testing.T) {
	t.Parallel()
	rec := &recordingTB{TB: t}
	site := NewSite(rec, Options{Logger: slog.New(slog.DiscardHandler)})
	db, err := site.openControllerDB(9, site.newGroup("controller 9"))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const long = holdBudget + 200*time.Millisecond
	ended := make(chan error, 1)
	time.AfterFunc(long, func() { ended <- tx.Rollback() })
	start := time.Now()
	if err := site.Settle(pacingCtx(t)); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < long || rec.logs.Load() != 0 {
		t.Errorf("settled after %v with %d logs, want the transaction's %v and none", d, rec.logs.Load(), long)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}

	timer := site.Fake().NewTimer(time.Second)
	defer timer.Stop()
	if err := site.Step(pacingCtx(t), time.Second); err != nil {
		t.Fatal(err)
	}
	if rec.logs.Load() != 1 {
		t.Errorf("%d logs for a timer nobody reads, want 1", rec.logs.Load())
	}
	if s := site.inflightString(); !strings.Contains(s, "not received") {
		t.Errorf("in flight %q", s)
	}
}

// TestAdvance: Advance reaches a deadline a timer within d arms and leaves the
// clock at the end of d; without a fake clock it fails.
func TestAdvance(t *testing.T) {
	t.Parallel()
	site := NewSite(t, Options{Logger: slog.New(slog.DiscardHandler)})
	var chained atomic.Int64
	site.Fake().AfterFunc(time.Second, func() {
		site.Fake().AfterFunc(time.Second, func() { chained.Store(int64(site.Fake().Monotonic())) })
	})
	if err := site.Advance(pacingCtx(t), time.Minute); err != nil {
		t.Fatal(err)
	}
	if at := time.Duration(chained.Load()); at != 2*time.Second {
		t.Errorf("the timer the first one started fired at %v", at)
	}
	if now := site.Fake().Monotonic(); now != time.Minute {
		t.Errorf("the clock stands at %v", now)
	}
	wall := NewSite(t, Options{Logger: slog.New(slog.DiscardHandler), Clock: clock.System{}})
	if err := wall.Advance(pacingCtx(t), time.Second); err == nil {
		t.Error("Advance on a wall-clock site did not fail")
	}
}
