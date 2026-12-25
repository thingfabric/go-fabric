// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

// White-box tests for the StartReaper background sweep — the production
// activation path (node/security.go calls StartReaper with
// [SessionIdleTimeout] and a one-minute poll; the bridge's receive and
// seal chokepoints refresh MarkActiveRx / MarkActiveTx). The reaper is
// this module's own: matter.js has none (BD-Matter-IdleSessionReaper).
// The two activity stamps it reads follow matter.js's notifyActivity
// (Session.ts:142-148 at effbe2151); the
// graceful farewell semantics of the sweep itself are pinned in
// manager_close_parity_test.go.
//
// The reaper ticks on a clocktest.Fake: a test moves the clock poll by
// poll until the effect it waits for (a session's close hook) arrived, so
// no assertion depends on how fast the machine is. A negative assertion
// (a session survives) is read after a control session — idle, opened
// beside it — was reaped: the sweep that reaped the control saw the other
// session too.

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
)

const (
	reaperTestIdle = 30 * time.Second
	reaperTestPoll = 10 * time.Second
	// reaperTestSteps bounds a wait: each step is one poll of fake time
	// and a Fake.Yield, so the bound is wall time only when the reaper
	// goroutine does not run at all.
	reaperTestSteps = 10_000
)

// newReaperManager is a manager on a fake clock with its close hooks
// recorded and its reaper running; the reaper stops with the test.
func newReaperManager(t *testing.T) (*Manager, *clocktest.Fake, *closeRecorder) {
	t.Helper()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	m := NewManager()
	m.SetClock(clk)
	rec := &closeRecorder{}
	rec.wire(m)
	m.StartReaper(context.Background(), reaperTestIdle, reaperTestPoll)
	t.Cleanup(m.StopReaper)
	return m, clk, rec
}

// openReaperSession opens a PASE session on m for localID.
func openReaperSession(t *testing.T, m *Manager, localID uint64) *Entry {
	t.Helper()
	e, err := openPaseFresh(m, datatype.NodeID(localID), 0xA11, 0x2222, []byte("shared-secret"))
	if err != nil {
		t.Fatalf("OpenFromPase: %v", err)
	}
	return e
}

// advanceUntilClosed moves the clock poll by poll — running each before
// a step — until the close hook fired for id.
func advanceUntilClosed(t *testing.T, clk *clocktest.Fake, rec *closeRecorder, id datatype.SessionID, each func()) {
	t.Helper()
	for range reaperTestSteps {
		if _, closed, _, _ := rec.snapshot(); slices.Contains(closed, id) {
			return
		}
		if each != nil {
			each()
		}
		clk.Advance(reaperTestPoll)
		clk.Yield()
	}
	t.Fatalf("session %d was not reaped within %d polls", id, reaperTestSteps)
}

// TestStartReaper_EvictsIdleSessionGracefully verifies the end-to-end
// background path: a session whose last activity falls behind the idle
// TTL is evicted by the periodic sweep, with the graceful CloseSession
// notifier and the close cascade firing exactly as for a direct
// reapIdle call.
func TestStartReaper_EvictsIdleSessionGracefully(t *testing.T) {
	t.Parallel()
	m, clk, rec := newReaperManager(t)
	entry := openReaperSession(t, m, 0xB0B)
	entry.MarkActiveRx() // traffic once, then silence

	advanceUntilClosed(t, clk, rec, entry.sessionID, nil)
	if n := m.Active(); n != 0 {
		t.Fatalf("Active() = %d, want 0 — reaper did not evict the idle session", n)
	}
	// The graceful notifier runs before the close cascade (reapIdle), so
	// both are recorded once the close hook fired.
	graceful, closed, _, _ := rec.snapshot()
	if len(graceful) != 1 || graceful[0] != entry.sessionID {
		t.Errorf("graceful notifier calls = %v, want [%d]", graceful, entry.sessionID)
	}
	if len(closed) != 1 || closed[0] != entry.sessionID {
		t.Errorf("onSessionClose calls = %v, want [%d]", closed, entry.sessionID)
	}
	if clk.Now().Before(time.UnixMilli(1_700_000_000_000).Add(reaperTestIdle)) {
		t.Errorf("reaped at %v, before the idle timeout", clk.Now())
	}
}

// TestStartReaper_ActiveSessionSurvivesSweeps verifies the keep-alive
// contract the production TTL depends on: a session whose peer keeps
// sending (subscription heartbeat acks → MarkActiveRx) survives many
// sweep intervals, and only becomes reap-eligible once the traffic
// stops. Concurrent marking against the running sweep also exercises
// the Entry/Manager locking under -race.
func TestStartReaper_ActiveSessionSurvivesSweeps(t *testing.T) {
	t.Parallel()
	m, clk, rec := newReaperManager(t)
	active := openReaperSession(t, m, 0xB0B)
	active.MarkActiveRx()

	// Three controls in a row, each idle from its open: every one is
	// reaped while the active session, marked every poll, stays.
	for i := range 3 {
		control := openReaperSession(t, m, 0xC00+uint64(i))
		control.MarkActiveRx()
		advanceUntilClosed(t, clk, rec, control.sessionID, active.MarkActiveRx)
		if _, closed, _, _ := rec.snapshot(); slices.Contains(closed, active.sessionID) {
			t.Fatalf("round %d: the reaper evicted the active session", i)
		}
	}
	if n := m.Active(); n != 1 {
		t.Fatalf("Active() = %d during live traffic, want 1", n)
	}

	// Silence: the session must now age out.
	advanceUntilClosed(t, clk, rec, active.sessionID, nil)
	if n := m.Active(); n != 0 {
		t.Fatalf("Active() = %d after traffic stopped, want 0", n)
	}
}

// TestReapIdleTakesANeverUsedSessionAfterTheTimeout pins the idle clock
// of a session that never carried a message: it starts at the session's
// creation, so the session survives every sweep inside one idle timeout —
// commissioning may still be in flight — and is reaped by the first sweep
// past it, with the close cascade of any other idle session. A zero
// last-activity time that exempted the session for good would fail here.
func TestReapIdleTakesANeverUsedSessionAfterTheTimeout(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	m := NewManager()
	m.SetClock(clk)
	rec := &closeRecorder{}
	rec.wire(m)
	never := openReaperSession(t, m, 0xB0B)
	if la := never.LastActivity(); !la.IsZero() {
		t.Fatalf("LastActivity() = %v on a session that never carried a message, want zero", la)
	}

	clk.Advance(reaperTestIdle - time.Second)
	m.reapIdle(reaperTestIdle)
	if n := m.Active(); n != 1 {
		t.Fatalf("Active() = %d one second before the idle timeout, want 1 — a young never-used session must stay", n)
	}

	clk.Advance(2 * time.Second)
	m.reapIdle(reaperTestIdle)
	if n := m.Active(); n != 0 {
		t.Fatalf("Active() = %d one idle timeout after creation, want 0 — a never-used session must be reaped", n)
	}
	graceful, closed, _, _ := rec.snapshot()
	if !slices.Contains(graceful, never.sessionID) || !slices.Contains(closed, never.sessionID) {
		t.Errorf("close hooks (graceful %v / closed %v) did not fire for session %d", graceful, closed, never.sessionID)
	}
}

// TestReapIdleIgnoresAWallClockStep: a clock set forward past the idle
// timeout and the placeholder TTL ages nothing — no session is closed and no
// handshake loses its id; the monotonic reading does. The clock's Now
// carries no monotonic part, as an injected one's may not.
func TestReapIdleIgnoresAWallClockStep(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	m := NewManager()
	m.SetClock(clk)
	openReaperSession(t, m, 0xB0B)                // never carried a message
	openReaperSession(t, m, 0xB0C).MarkActiveRx() // carried one
	if _, err := m.AllocateStake(); err != nil {
		t.Fatal(err)
	}

	clk.StepWall(24 * time.Hour)
	m.reapIdle(reaperTestIdle)
	if n := m.Active(); n != 3 {
		t.Fatalf("Active() = %d after the wall clock was set forward, want all 3", n)
	}
	clk.Advance(max(reaperTestIdle, PlaceholderIDTTL) + time.Second)
	m.reapIdle(reaperTestIdle)
	if n := m.Active(); n != 0 {
		t.Fatalf("Active() = %d after the timeouts elapsed, want 0", n)
	}
}

// TestStopReaperWaitsForTheReaper pins the reaper's owner (ADR 0026
// principle 5): StopReaper returns once the goroutine returned — its
// deferred ticker Stop has run, so nothing is armed on the clock — is
// idempotent, and a second StartReaper while one runs starts none.
func TestStopReaperWaitsForTheReaper(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	m := NewManager()
	m.SetClock(clk)
	m.StopReaper() // safe without a reaper

	m.StartReaper(context.Background(), reaperTestIdle, reaperTestPoll)
	m.StartReaper(context.Background(), reaperTestIdle, reaperTestPoll)
	if n := clk.Pending(); n != 1 {
		t.Fatalf("%d tickers armed after two StartReaper calls, want 1", n)
	}
	m.StopReaper()
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d tickers armed after StopReaper, want 0 — the reaper goroutine still runs", n)
	}
	m.StopReaper()

	// The parent context's end stops it too; StopReaper then only waits.
	ctx, cancel := context.WithCancel(context.Background())
	m.StartReaper(ctx, reaperTestIdle, reaperTestPoll)
	cancel()
	m.StopReaper()
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d tickers armed after the parent's cancel and StopReaper, want 0", n)
	}
}

// TestReapIdleAsksTheExemptionOutsideTheLock pins the reap exemption: an
// idle session the exemption spares stays, one it does not spare is
// reaped in the same sweep, and the exemption runs outside the manager's
// lock — it may call back into the manager.
func TestReapIdleAsksTheExemptionOutsideTheLock(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	m := NewManager()
	m.SetClock(clk)
	spared := openReaperSession(t, m, 0xB0B)
	reaped := openReaperSession(t, m, 0xB0C)
	var asked []datatype.SessionID
	subscribed := true
	rec := &closeRecorder{keepsIdle: func(id datatype.SessionID) bool {
		asked = append(asked, id)
		if _, err := m.Get(id); err != nil { // re-enters the manager
			t.Errorf("Get(%d) inside the exemption: %v", id, err)
		}
		return subscribed && id == spared.sessionID
	}}
	rec.wire(m)

	clk.Advance(reaperTestIdle + time.Second)
	m.reapIdle(reaperTestIdle)
	if !slices.Contains(asked, spared.sessionID) || !slices.Contains(asked, reaped.sessionID) {
		t.Fatalf("exemption asked for %v, want both idle sessions", asked)
	}
	if _, err := m.Get(spared.sessionID); err != nil {
		t.Fatalf("the exempt session was reaped: %v", err)
	}
	if _, err := m.Get(reaped.sessionID); err == nil {
		t.Fatal("the idle session the exemption did not spare survived")
	}
	_, closed, _, _ := rec.snapshot()
	if !slices.Equal(closed, []datatype.SessionID{reaped.sessionID}) {
		t.Fatalf("close hook fired for %v, want [%d]", closed, reaped.sessionID)
	}

	// Without the exemption the next sweep takes it.
	subscribed = false
	m.reapIdle(reaperTestIdle)
	if _, err := m.Get(spared.sessionID); err == nil {
		t.Fatal("the idle session survived a sweep without the exemption")
	}
}
