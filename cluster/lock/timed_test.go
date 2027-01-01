// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/timedstate"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// timedLock is a lock that keeps its own LockState, on a fake clock.
type timedLock struct {
	t   *testing.T
	clk *clocktest.Fake
	hw  *testHardware
	srv *lock.DoorLockServer
}

func newTimedLock(t *testing.T, clk *clocktest.Fake, state *lockdef.LockStateEnum) *timedLock {
	t.Helper()
	l := &timedLock{t: t, clk: clk, hw: &testHardware{}}
	relock := uint32(0)
	l.srv = mustServer(lock.New(t.Context(), lock.Config{Version: versiontest.Profile(), Hardware: l.hw, Clock: clk, LockState: state, AutoRelockTime: &relock}))
	l.hw.srv = l.srv
	return l
}

func (l *timedLock) start() *timedLock {
	l.t.Helper()
	if err := l.srv.MatterStart(l.t.Context()); err != nil {
		l.t.Fatal(err)
	}
	return l
}

func (l *timedLock) close() *timedLock {
	l.t.Helper()
	if err := l.srv.MatterClose(l.t.Context()); err != nil {
		l.t.Fatal(err)
	}
	return l
}

func (l *timedLock) invoke(cmd datatype.CommandID, fields any) {
	l.t.Helper()
	ctx := contract.WithSubject(l.t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	if _, err := l.srv.MatterInvoke(ctx, cmd, fields); err != nil {
		l.t.Fatal(err)
	}
}

func (l *timedLock) unlockFor(seconds uint16) *timedLock {
	l.t.Helper()
	l.invoke(lockdef.CmdUnlockWithTimeout, lockdef.UnlockWithTimeoutRequest{Timeout: seconds})
	return l
}

// relocks moves the clock by d and wants the relock to have run n times by then.
func (l *timedLock) relocks(d time.Duration, n int) {
	l.t.Helper()
	l.clk.Advance(d)
	count := func() (relocks int) {
		for _, c := range l.hw.snapshot() {
			if c.op.Source == lockdef.OperationSourceAuto {
				relocks++
			}
		}
		return relocks
	}
	l.clk.Yield()
	for end := time.Now().Add(10 * time.Second); count() < n && time.Now().Before(end); {
		l.clk.Yield()
	}
	if got := count(); got != n {
		l.t.Fatalf("%d relocks after %v, want %d", got, d, n)
	}
}

func timedClock() *clocktest.Fake { return clocktest.New(time.Unix(1_800_000_000, 0)) }

// TestStartLeavesALockedLock: a lock that is locked when it starts, or says so
// first, drops the kept relock for good.
func TestStartLeavesALockedLock(t *testing.T) {
	t.Parallel()
	locked := lockdef.LockStateLocked
	for name, state := range map[string]*lockdef.LockStateEnum{"locked": &locked, "unknown": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newTimedLock(t, timedClock(), state)
			timedOf(l.srv).Continue(t.Context(), timedstate.Taken{Duration: 30 * time.Second})
			l.start()
			for _, s := range []lockdef.LockStateEnum{lockdef.LockStateLocked, lockdef.LockStateUnlocked} {
				if err := l.srv.SetLockState(t.Context(), s); err != nil {
					t.Fatal(err)
				}
			}
			l.relocks(time.Hour, 0)
		})
	}
}

// TestALockedReportEndsAResumedRelock: once the lock was locked, a relock a start
// gave its time again does not meet the next unlock.
func TestALockedReportEndsAResumedRelock(t *testing.T) {
	t.Parallel()
	unlocked := lockdef.LockStateUnlocked
	l := newTimedLock(t, timedClock(), &unlocked)
	timedOf(l.srv).Continue(t.Context(), timedstate.Taken{Duration: 30 * time.Second})
	l.start()
	l.relocks(10*time.Second, 0)
	for _, s := range []lockdef.LockStateEnum{lockdef.LockStateLocked, lockdef.LockStateUnlocked} {
		if err := l.srv.SetLockState(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	l.relocks(time.Hour, 0)
}

// TestTakenRelockGoesOn: what a closed lock had left goes on in the one that takes
// it over, at once when it has run out, and a command that was quicker stands.
func TestTakenRelockGoesOn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		gap  time.Duration
		left time.Duration
	}{"time left": {5 * time.Second, 15 * time.Second}, "run out": {time.Minute, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clk := timedClock()
			old := newTimedLock(t, clk, nil).start().unlockFor(30)
			old.relocks(10*time.Second, 0)
			old.close()
			clk.Advance(c.gap)
			state := timedOf(old.srv).Take(t.Context(), nil)
			if again := timedOf(old.srv).Take(t.Context(), nil); again != (timedstate.Taken{}) {
				t.Errorf("taken twice: %+v", again)
			}
			next := newTimedLock(t, clk, nil).start()
			timedOf(next.srv).Continue(t.Context(), state)
			if d := timedOf(next.srv).State.Duration(); d != 30*time.Second {
				t.Errorf("%v kept, want the whole duration", d)
			}
			if c.left > 0 {
				next.relocks(c.left-time.Second, 0)
				next.relocks(time.Second, 1)
			} else {
				next.relocks(0, 1)
			}
			old.relocks(time.Hour, 0)
		})
	}
	t.Run("a command was quicker", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), nil).start().unlockFor(60)
		timedOf(l.srv).Continue(t.Context(), timedstate.Taken{Duration: 30 * time.Second, Running: true, Remaining: time.Second})
		l.relocks(59*time.Second, 0)
		l.relocks(time.Second, 1)
	})
}

// TestRefusedRelockWaitsForTheNextStart: a relock the hardware refused is not
// repeated while the server runs; the next start gives it its time again.
func TestRefusedRelockWaitsForTheNextStart(t *testing.T) {
	t.Parallel()
	l := newTimedLock(t, timedClock(), nil).start().unlockFor(30)
	l.hw.fail(errors.New("jammed"))
	l.relocks(30*time.Second, 1)
	l.start()
	l.relocks(time.Hour, 1)
	l.hw.fail(nil)
	l.close().start()
	l.relocks(29*time.Second, 1)
	l.relocks(time.Second, 2)
}

// TestALateLockedKeepsTheRelock: a lock that reports its state keeps the relock
// while it still reads Locked after the command, and drops it once it was open.
func TestALateLockedKeepsTheRelock(t *testing.T) {
	t.Parallel()
	src := &reportingLock{locked: true}
	srv := mustServer(lock.New(t.Context(), lock.Config{Version: versiontest.Profile(), Source: src, Clock: timedClock()}))
	if err := srv.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	told := make(chan struct{}, 8)
	defer timedOf(srv).OnChange(func(context.Context) { told <- struct{}{} })()
	ctx := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	if _, err := srv.MatterInvoke(ctx, lockdef.CmdUnlockWithTimeout, lockdef.UnlockWithTimeoutRequest{Timeout: 30}); err != nil {
		t.Fatal(err)
	}
	<-told
	src.asked = make(chan struct{}, 8)
	for _, locked := range []bool{true, false} {
		src.report(locked)
		<-src.asked
		if d := timedOf(srv).State.Duration(); d != 30*time.Second {
			t.Fatalf("%v kept with locked %t", d, locked)
		}
	}
	// The report before has to be looked at first; it told nobody.
	if err := srv.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	src.report(true)
	<-told
	if d := timedOf(srv).State.Duration(); d != 0 {
		t.Errorf("%v kept after the lock was locked", d)
	}
	if err := srv.MatterClose(t.Context()); err != nil {
		t.Fatal(err)
	}
	if src.tell != nil {
		t.Error("a closed server still follows its source")
	}
}

// reportingLock is a lock whose commands move nothing at once.
type reportingLock struct {
	locked bool
	asked  chan struct{}
	tell   func(context.Context)
}

func (r *reportingLock) report(locked bool) { r.locked = locked; r.tell(context.Background()) }

func (r *reportingLock) OnMatterValueChanged(cb func(context.Context)) func() {
	r.tell = cb
	return func() { r.tell = nil }
}
func (*reportingLock) IsJammed(context.Context) bool { return false }
func (r *reportingLock) IsLocked(context.Context) (locked, observed bool) {
	locked = r.locked
	select {
	case r.asked <- struct{}{}:
	default:
	}
	return locked, true
}
func (*reportingLock) LockDoor(context.Context) error   { return nil }
func (*reportingLock) UnlockDoor(context.Context) error { return nil }
func (*reportingLock) UnboltDoor(context.Context) error { return nil }

// TestCloseBehindARunningCommand: the close waits for the command and keeps its
// relock; a close that gives up, and one from inside the host's call, leave it to
// the command, which gives the relock to the server in place.
func TestCloseBehindARunningCommand(t *testing.T) {
	t.Parallel()
	want := timedstate.Taken{Duration: 30 * time.Second, Running: true, Remaining: 30 * time.Second}
	for name, inside := range map[string]bool{"given up": false, "inside the host's call": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hw := &closingHardware{}
			srv := mustServer(lock.New(t.Context(), lock.Config{Version: versiontest.Profile(), Hardware: hw, Clock: timedClock()}))
			if err := srv.MatterStart(t.Context()); err != nil {
				t.Fatal(err)
			}
			var late []timedstate.Taken
			hw.do = func(ctx context.Context) {
				if !inside {
					ended, cancel := context.WithCancel(t.Context())
					cancel()
					ctx = ended
				}
				if err := srv.MatterClose(ctx); (err == nil) != inside {
					t.Errorf("MatterClose: %v", err)
				}
				taken := timedOf(srv).Take(ctx, func(_ context.Context, s timedstate.Taken) { late = append(late, s) })
				if taken != (timedstate.Taken{}) {
					t.Errorf("taken %+v before the command ended", taken)
				}
			}
			ctx := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
			unlock := func() {
				t.Helper()
				if _, err := srv.MatterInvoke(ctx, lockdef.CmdUnlockWithTimeout, lockdef.UnlockWithTimeoutRequest{Timeout: 30}); err != nil {
					t.Fatal(err)
				}
			}
			unlock()
			hw.do = nil
			unlock() // one that reaches the closed server
			if !slices.Equal(late, []timedstate.Taken{want, want}) || timedOf(srv).State.Duration() != 0 {
				t.Errorf("passed on %+v, %v kept; want %+v twice and none", late, timedOf(srv).State.Duration(), want)
			}
			if err := srv.MatterStart(t.Context()); err != nil {
				t.Fatal(err)
			}
			unlock()
			if len(late) != 2 || timedOf(srv).State.Duration() != 30*time.Second {
				t.Errorf("a server served again passed on %d states, %v kept", len(late), timedOf(srv).State.Duration())
			}
		})
	}
}

// closingHardware runs do in a call.
type closingHardware struct{ do func(ctx context.Context) }

func (h *closingHardware) HandleLockOperation(ctx context.Context, _ lock.LockOperation) error {
	if h.do != nil {
		h.do(ctx)
	}
	return nil
}

// TestAStartEndsTheOldDeadline: what a close cut short is the next server's only
// until this one starts again. Taken after that, it gives no deadline of the run
// before.
func TestAStartEndsTheOldDeadline(t *testing.T) {
	t.Parallel()
	t.Run("the duration was dropped", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), nil).start().unlockFor(30)
		l.report(lockdef.LockStateUnlocked, lockdef.LockStateLocked)
		l.close().start().clk.Advance(time.Hour)
		if got := timedOf(l.close().srv).Take(t.Context(), nil); got != (timedstate.Taken{}) {
			t.Errorf("taken %+v, want nothing", got)
		}
	})
	t.Run("the state is unknown", func(t *testing.T) {
		t.Parallel()
		clk := timedClock()
		srv := mustServer(lock.New(t.Context(), lock.Config{Version: versiontest.Profile(), Source: &unknownLock{}, Clock: clk}))
		l := &timedLock{t: t, clk: clk, srv: srv}
		l.start().unlockFor(30).close().start().clk.Advance(time.Hour)
		if got, want := timedOf(l.close().srv).Take(t.Context(), nil), (timedstate.Taken{Duration: 30 * time.Second}); got != want {
			t.Errorf("taken %+v, want %+v", got, want)
		}
	})
}

// report has the lock say each of states by itself.
func (l *timedLock) report(states ...lockdef.LockStateEnum) {
	l.t.Helper()
	for _, s := range states {
		if err := l.srv.SetLockState(l.t.Context(), s); err != nil {
			l.t.Fatal(err)
		}
	}
}

// unknownLock never knows its state.
type unknownLock struct{ reportingLock }

func (*unknownLock) IsLocked(context.Context) (locked, observed bool) { return false, false }

// TestAPlaceholderStateIsNotJudged: a waiting relock asks for the state once the
// server is served, not for the one it was built with.
func TestAPlaceholderStateIsNotJudged(t *testing.T) {
	t.Parallel()
	locked := lockdef.LockStateLocked
	l := newTimedLock(t, timedClock(), &locked)
	timedOf(l.srv).Continue(t.Context(), timedstate.Taken{Duration: 30 * time.Second})
	l.report(lockdef.LockStateUnlocked)
	l.start()
	l.relocks(29*time.Second, 0)
	l.relocks(time.Second, 1)
}

// TestLockingEndsTheRelock: a lock that says it is locked has ended the time of the
// unlock before, a command's as well as one a start gave anew, also in a server it
// was handed to. Without AutoRelockTime an unlock by hand after it has none, one by a
// command its own.
func TestLockingEndsTheRelock(t *testing.T) {
	t.Parallel()
	unlocked := lockdef.LockStateUnlocked
	for name, build := range map[string]func(t *testing.T) *timedLock{
		"UnlockWithTimeout": func(t *testing.T) *timedLock {
			t.Helper()
			return newTimedLock(t, timedClock(), nil).start().unlockFor(30)
		},
		"resumed and handed on": func(t *testing.T) *timedLock {
			t.Helper()
			first := newTimedLock(t, timedClock(), &unlocked)
			timedOf(first.srv).Continue(t.Context(), timedstate.Taken{Duration: 30 * time.Second})
			first.start().close()
			next := newTimedLock(t, first.clk, &unlocked)
			timedOf(next.srv).Continue(t.Context(), timedOf(first.srv).Take(t.Context(), nil))
			return next.start()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := build(t)
			l.relocks(10*time.Second, 0)
			l.report(lockdef.LockStateLocked, lockdef.LockStateUnlocked)
			if d := timedOf(l.srv).State.Duration(); d != 0 {
				t.Errorf("%v kept after the lock was locked", d)
			}
			l.relocks(time.Hour, 0)
			l.unlockFor(20)
			l.relocks(19*time.Second, 0)
			l.relocks(time.Second, 1)
		})
	}
}

// TestHostCallsHoldNoLock: the lock of the host is asked, and its subscription
// ended, while the server answers others.
func TestHostCallsHoldNoLock(t *testing.T) {
	t.Parallel()
	src := &askingLock{}
	srv := mustServer(lock.New(t.Context(), lock.Config{Version: versiontest.Profile(), Source: src, Clock: timedClock()}))
	src.ask = func() {
		answered := make(chan struct{})
		go func() { defer close(answered); srv.Users() }() // takes the server's lock
		// No wall-clock guard (clock.TestSleepRatchet): a host called under the
		// server's lock leaves this receive blocked until go test's -timeout.
		<-answered
	}
	l := &timedLock{t: t, srv: srv}
	l.start().unlockFor(30).close()
}

// askingLock runs ask in each call of the server.
type askingLock struct {
	reportingLock
	ask func()
}

func (a *askingLock) call() {
	if a.ask != nil {
		a.ask()
	}
}

func (a *askingLock) IsLocked(context.Context) (locked, observed bool) { a.call(); return false, true }

func (a *askingLock) OnMatterValueChanged(func(context.Context)) func() { return a.call }

// TestCloseWaitsForTheCommand: the relock of a command the lock still carries out
// is kept when MatterClose returns.
func TestCloseWaitsForTheCommand(t *testing.T) {
	t.Parallel()
	hw := &closingHardware{}
	clk := timedClock()
	srv := mustServer(lock.New(t.Context(), lock.Config{Version: versiontest.Profile(), Hardware: hw, Clock: clk}))
	reached, held, answered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	hw.do = func(context.Context) { close(reached); <-held }
	go func() {
		defer close(answered)
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
		if _, err := srv.MatterInvoke(ctx, lockdef.CmdUnlockWithTimeout, lockdef.UnlockWithTimeoutRequest{Timeout: 30}); err != nil {
			t.Error(err)
		}
	}()
	<-reached
	closed := make(chan error, 2)
	go func() { closed <- srv.MatterClose(context.Background()) }()
	for range 100 {
		clk.Yield()
	}
	select {
	case err := <-closed:
		t.Errorf("MatterClose returned %v beside the command", err)
		closed <- nil
	default:
	}
	close(held)
	if err := <-closed; err != nil {
		t.Error(err)
	}
	if d := timedOf(srv).State.Duration(); d != 30*time.Second {
		t.Errorf("%v kept when MatterClose returned", d)
	}
	<-answered
}

// relockAfter serves AutoRelockTime with d.
func (l *timedLock) relockAfter(d time.Duration) *timedLock {
	l.t.Helper()
	if err := l.srv.Set(l.t.Context(), lockdef.AttrAutoRelockTime, uint32(d/time.Second)); err != nil {
		l.t.Fatal(err)
	}
	return l
}

// TestEveryUnlockStartsTheRelock: with AutoRelockTime the lock locks again after an
// unlock from any source, counted from the first report of it.
func TestEveryUnlockStartsTheRelock(t *testing.T) {
	t.Parallel()
	const auto = 30 * time.Second
	locked, unlocked := lockdef.LockStateLocked, lockdef.LockStateUnlocked
	unlatched, jammed := lockdef.LockStateUnlatched, lockdef.LockStateNotFullyLocked
	t.Run("by hand, and told again", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), &locked).relockAfter(auto).start()
		for n := 1; n <= 2; n++ {
			l.report(unlocked)
			if d := timedOf(l.srv).State.Duration(); d != auto {
				t.Fatalf("%v kept, want %v", d, auto)
			}
			l.relocks(10*time.Second, n-1)
			l.report(unlocked)
			l.relocks(19*time.Second, n-1)
			l.relocks(time.Second, n)
		}
	})
	t.Run("locked before its end", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), &locked).relockAfter(auto).start()
		l.invoke(lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{})
		l.relocks(10*time.Second, 0)
		l.report(locked, locked)
		if d := timedOf(l.srv).State.Duration(); d != 0 {
			t.Errorf("%v kept after the lock was locked", d)
		}
		l.relocks(time.Hour, 0)
	})
	t.Run("locked for a moment", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), &locked).relockAfter(auto).start().unlockFor(60)
		l.relocks(10*time.Second, 0)
		l.report(locked, unlocked)
		l.relocks(29*time.Second, 0)
		l.relocks(time.Second, 1)
	})
	t.Run("without the attribute's time", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), &locked).start().unlockFor(60)
		l.report(locked, unlocked)
		l.relocks(time.Hour, 0)
	})
	t.Run("before the start", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), &locked).relockAfter(auto)
		l.report(unlocked)
		l.relocks(time.Hour, 0)
		l.start().relocks(29*time.Second, 0)
		l.relocks(time.Second, 1)
	})
	t.Run("the start has a time of its own", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), &unlocked).relockAfter(auto)
		timedOf(l.srv).Continue(t.Context(), timedstate.Taken{Duration: time.Minute})
		l.start().relocks(59*time.Second, 0)
		l.relocks(time.Second, 1)
	})
	t.Run("after a relock that failed", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), &locked).relockAfter(auto).start()
		l.hw.fail(errors.New("refused"))
		l.report(unlocked)
		l.relocks(auto, 1)
		l.hw.fail(nil)
		l.report(unlocked, jammed, unlocked)
		l.relocks(time.Hour, 1)
		l.report(unlatched)
		l.relocks(29*time.Second, 1)
		l.relocks(time.Second, 2)
	})
	t.Run("unlatched", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), &locked).relockAfter(auto).start()
		l.report(unlatched)
		l.relocks(29*time.Second, 0)
		l.relocks(time.Second, 1)
	})
	t.Run("not fully locked starts none", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), &locked).relockAfter(auto).start()
		l.report(jammed)
		l.relocks(time.Hour, 0)
		l.close().start().relocks(time.Hour, 0)
		l.report(unlocked)
		l.relocks(29*time.Second, 0)
		l.relocks(time.Second, 1)
	})
	t.Run("not fully locked ends none", func(t *testing.T) {
		t.Parallel()
		l := newTimedLock(t, timedClock(), &locked).relockAfter(auto).start()
		l.report(unlocked)
		l.relocks(10*time.Second, 0)
		l.report(jammed)
		l.relocks(19*time.Second, 0)
		l.relocks(time.Second, 1)
	})
}

// TestACommandsTimeIsItsOwn: the host's report of the unlock a command made, before
// or after the command returned, does not put AutoRelockTime in the place of its
// time. A command with no time has AutoRelockTime.
func TestACommandsTimeIsItsOwn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		seconds uint16
		want    time.Duration
	}{"longer": {60, 60 * time.Second}, "none": {0, 30 * time.Second}} {
		for _, inside := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, told inside the call: %t", name, inside), func(t *testing.T) {
				t.Parallel()
				hw := &closingHardware{}
				l := newTimedLock(t, timedClock(), nil)
				state, auto := lockdef.LockStateLocked, uint32(30)
				l.srv = mustServer(lock.New(t.Context(), lock.Config{Version: versiontest.Profile(), Hardware: hw, Clock: l.clk, LockState: &state, AutoRelockTime: &auto}))
				l.start()
				hw.do = func(context.Context) {
					if inside {
						l.report(lockdef.LockStateUnlocked)
					}
				}
				l.unlockFor(c.seconds)
				moved := make(chan struct{}, 2)
				hw.do = func(context.Context) { moved <- struct{}{} }
				l.report(lockdef.LockStateUnlocked)
				if d := timedOf(l.srv).State.Duration(); d != c.want {
					t.Fatalf("%v kept, want %v", d, c.want)
				}
				l.clk.Advance(c.want - time.Second)
				l.clk.Yield()
				if len(moved) != 0 {
					t.Fatal("relocked a second early")
				}
				l.clk.Advance(time.Second)
				<-moved
			})
		}
	}
}

// TestARelockBesideAnotherIsKept: a relock that an unlock starts while the one before
// still moves the lock keeps its duration.
func TestARelockBesideAnotherIsKept(t *testing.T) {
	t.Parallel()
	hw, src, clk, auto := &closingHardware{}, &slowLock{}, timedClock(), uint32(30)
	srv := mustServer(lock.New(t.Context(), lock.Config{Version: versiontest.Profile(), Hardware: hw, Source: src, Clock: clk, AutoRelockTime: &auto}))
	tell := func(locked bool) {
		src.set(func() bool { return locked })
		if err := srv.MatterStart(t.Context()); err != nil { // asks at once
			t.Error(err)
		}
	}
	srv.SetEndpoint(3)
	tell(false)
	hw.do = func(context.Context) { tell(true); tell(false) }
	moved := make(chan struct{})
	srv.SetMatterEventEmitter(emitFunc(func() { close(moved) })) // the relock's last step
	clk.Advance(30 * time.Second)
	<-moved
	if d := timedOf(srv).State.Duration(); d != 30*time.Second {
		t.Errorf("%v kept beside the running relock, want 30s", d)
	}
}

// emitFunc is called for an event.
type emitFunc func()

func (f emitFunc) MatterEmitEvent(context.Context, datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	f()
}

// TestAnOldAnswerIsNotJudged: of two questions to the lock, the one asked last
// counts, whichever is answered first.
func TestAnOldAnswerIsNotJudged(t *testing.T) {
	t.Parallel()
	src := &slowLock{}
	auto := uint32(30)
	srv := mustServer(lock.New(t.Context(), lock.Config{Version: versiontest.Profile(), Source: src, Clock: timedClock(), AutoRelockTime: &auto}))
	start := func() {
		t.Helper()
		if err := srv.MatterStart(t.Context()); err != nil { // asks at once
			t.Error(err)
		}
	}
	start()
	asked, answer, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	src.set(func() bool { close(asked); <-answer; return true })
	go func() { defer close(done); start() }()
	<-asked
	src.set(func() bool { return false })
	start()
	close(answer)
	<-done
	if d := timedOf(srv).State.Duration(); d != 30*time.Second {
		t.Errorf("%v kept, want the relock of the open lock", d)
	}
}

// TestACachedLockedLeavesARelock: a source that answers the state from before the
// unlock once more, after it said unlocked, costs the time but not the relock.
func TestACachedLockedLeavesARelock(t *testing.T) {
	t.Parallel()
	src, auto := &slowLock{}, uint32(30)
	srv := mustServer(lock.New(t.Context(), lock.Config{Version: versiontest.Profile(), Source: src, Clock: timedClock(), AutoRelockTime: &auto}))
	for i, locked := range []bool{true, false, true, false} {
		src.set(func() bool { return locked })
		if err := srv.MatterStart(t.Context()); err != nil { // asks at once
			t.Fatal(err)
		}
		if i == 0 {
			ctx := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
			if _, err := srv.MatterInvoke(ctx, lockdef.CmdUnlockWithTimeout, lockdef.UnlockWithTimeoutRequest{Timeout: 60}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if d := timedOf(srv).State.Duration(); d != 30*time.Second {
		t.Errorf("%v kept, want the relock of the open lock", d)
	}
}

// slowLock answers IsLocked with the function set last, unknown without one.
type slowLock struct {
	reportingLock
	mu     sync.Mutex
	answer func() bool
}

func (s *slowLock) set(answer func() bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

func (s *slowLock) IsLocked(context.Context) (locked, observed bool) {
	s.mu.Lock()
	answer := s.answer
	s.mu.Unlock()
	if answer == nil {
		return false, false
	}
	return answer(), true
}

// timedOf is srv's timed state as it is stored and handed over.
func timedOf(srv contract.KeptStateKeeper) timedstate.Kept {
	for _, s := range srv.MatterKeptStates() {
		if k, ok := s.(timedstate.Kept); ok {
			return k
		}
	}
	return timedstate.Kept{}
}
