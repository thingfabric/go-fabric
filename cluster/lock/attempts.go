// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/timedstate"
	"thingfabric.dev/go-fabric/store"
)

// maxLockout is the longest UserCodeTemporaryDisableTime, a uint8 of seconds: a
// stored duration beyond it is not one the lock wrote.
const maxLockout = 255 * time.Second

// attempts is the record of a lock's wrong codes: how many since the last right one,
// the lockout that follows too many, and the fabrics' guesses at codes
// ([credentialGuesses]). Every server that took the place of another one shares it
// ([keptLockout]), a closed one that still carries out a command too.
//
// Its times are [clock.MonotonicOf] readings, so a step of the wall clock neither
// ends nor extends a lockout. They mean nothing in another process, and what was
// left cannot be told there: a stored lockout runs whole again.
type attempts struct {
	clock clock.Clock

	// one is held from the question whether an attempt is allowed until it is
	// counted ([attempts.attempt]). It is taken under a server's mu and before mu.
	one sync.Mutex

	// mu is taken under a server's mu and covers no call out.
	mu    sync.Mutex
	count int
	// lockout is the duration of a lockout, zero for none; it ends at ends. waits:
	// it is one of an earlier run, whose time begins with the server's start.
	lockout, ends time.Duration
	waits         bool
	guesses       map[datatype.FabricIndex]*credentialGuesses
	// servers are the started ones, which are told of a lockout's begin and end;
	// changed says that there is one to tell.
	servers map[*DoorLockServer]struct{}
	changed bool
}

// attempt begins an attempt at a code; done ends it, once it was judged and counted.
// Two servers of one record judge one after the other, so the second knows what the
// first counted, and no more codes are tried than the limit allows.
func (a *attempts) attempt() (done func()) {
	a.one.Lock()
	return a.one.Unlock
}

// lockedOut reports a running lockout.
func (a *attempts) lockedOut() bool { return a.running() > 0 }

// running is the whole duration of the running lockout, zero for none.
func (a *attempts) running() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.waits || clock.MonotonicOf(a.clock) < a.ends {
		return a.lockout
	}
	return 0
}

// wrong counts a wrong code and reports that it was the last one allowed: the count
// starts anew and a lockout of disable begins.
func (a *attempts) wrong(limit int, disable time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.count++
	if a.count < limit {
		return false
	}
	a.count = 0
	a.lockout, a.ends, a.waits, a.changed = disable, clock.MonotonicOf(a.clock)+disable, false, true
	return true
}

// right is a right code: the count starts anew.
func (a *attempts) right() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.count = 0
}

// resume takes a lockout of an earlier run, unless the record has one.
func (a *attempts) resume(d time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if d <= 0 || a.lockout > 0 {
		return
	}
	a.lockout, a.waits, a.changed = min(d, maxLockout), true, true
}

// start has s told from now on, and the time of a waiting lockout begin.
func (a *attempts) start(s *DoorLockServer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.servers == nil {
		a.servers = map[*DoorLockServer]struct{}{}
	}
	a.servers[s] = struct{}{}
	if a.waits {
		a.waits, a.ends = false, clock.MonotonicOf(a.clock)+a.lockout
	}
}

func (a *attempts) stop(s *DoorLockServer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.servers, s)
}

// left is what a begun lockout has left. One that is over goes, and is told.
func (a *attempts) left() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lockout == 0 || a.waits {
		return 0
	}
	left := a.ends - clock.MonotonicOf(a.clock)
	if left <= 0 {
		a.lockout, a.changed = 0, true
		return 0
	}
	return left
}

// toTell returns the servers to tell of a lockout's begin or end since the last
// call; told is false without one.
func (a *attempts) toTell() (servers []*DoorLockServer, told bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	told, a.changed = a.changed, false
	return slices.Collect(maps.Keys(a.servers)), told
}

// guessesOf is the fabric's count, a new one when the time of the last passed. The
// caller holds mu.
func (a *attempts) guessesOf(fabric datatype.FabricIndex, disable time.Duration) *credentialGuesses {
	now := clock.MonotonicOf(a.clock)
	g := a.guesses[fabric]
	if g == nil || now-g.since >= disable {
		g = &credentialGuesses{since: now}
		if a.guesses == nil {
			a.guesses = map[datatype.FabricIndex]*credentialGuesses{}
		}
		a.guesses[fabric] = g
	}
	return g
}

// guessesSpent reports a fabric that reached the limit within the time.
func (a *attempts) guessesSpent(fabric datatype.FabricIndex, disable time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.guessesOf(fabric, disable).spent
}

// setAgain records that the fabric set the index and reports whether it had done so
// before.
func (a *attempts) setAgain(fabric datatype.FabricIndex, ref store.DoorLockCredentialRef, disable time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	g := a.guessesOf(fabric, disable)
	if slices.Contains(g.set, ref) {
		return true
	}
	g.set = append(g.set, ref)
	return false
}

// guess counts an attempt of the fabric and reports whether it reached the limit.
func (a *attempts) guess(fabric datatype.FabricIndex, limit int, disable time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	g := a.guessesOf(fabric, disable)
	g.count++
	if g.count < limit {
		return false
	}
	g.spent, g.since = true, clock.MonotonicOf(a.clock)
	return true
}

// dropFabric forgets the guesses of a fabric that is gone: its index may be
// another's next.
func (a *attempts) dropFabric(fabric datatype.FabricIndex) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.guesses, fabric)
}

// record is the record the server counts in.
func (s *DoorLockServer) record() *attempts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

// keptLockout is the lockout as the lock's [contract.KeptState]: the node stores its
// duration, nothing of an attempt. What was counted is the device's, not the server's
// that counted it, so the next server of the place counts in the same record: one
// count, one lockout, whichever of the two carries out a command.
type keptLockout struct{ s *DoorLockServer }

// Kind implements [contract.KeptState].
func (keptLockout) Kind() contract.KeptStateKind { return contract.KeptLockout }

// Value implements [contract.KeptState]: the whole duration of the running lockout.
func (k keptLockout) Value() string { return timedstate.FormatDuration(k.s.record().running()) }

// Restore implements [contract.KeptState]: refused from now on, and for the whole
// duration from the server's start.
func (k keptLockout) Restore(ctx context.Context, value string) error {
	d, err := timedstate.ParseDuration(value)
	if err == nil {
		k.s.resumeLockout(ctx, d)
	}
	return err
}

// Precede implements [contract.KeptState]: the next server shares the record before it
// is served, so no command reaches one that does not know of the attempts.
func (k keptLockout) Precede(ctx context.Context, next contract.KeptState) {
	if n, ok := next.(keptLockout); ok {
		n.s.shareAttempts(ctx, k.s.record())
		return
	}
	d := k.Value()
	slog.DebugContext(ctx, "matter.doorlock.lockout_record_not_shared", slog.String("successor", fmt.Sprintf("%T", next)), slog.String("lockout", d))
	if d != "" {
		_ = next.Restore(ctx, d) // one that reads none has no use for it
	}
}

// HandOver implements [contract.KeptState]. A server that shares the record already goes
// on as it is.
func (k keptLockout) HandOver(ctx context.Context, successor contract.KeptStateSuccessor) {
	if next, _ := successor(); next != nil {
		k.Precede(ctx, next)
	}
}

// Leave implements [contract.KeptState]: a lock that comes back is still locked out,
// and has its count.
func (keptLockout) Leave(context.Context) {}

// Drop implements [contract.KeptState]: the server counts from zero in a record of its
// own.
func (k keptLockout) Drop(ctx context.Context) {
	k.s.mu.Lock()
	k.s.countInLocked(ctx, &attempts{clock: k.s.clock, changed: true})
}

// OnChange implements [contract.KeptState].
func (k keptLockout) OnChange(cb func(ctx context.Context)) (unsubscribe func()) {
	s := k.s
	if cb == nil {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lockoutObservers == nil {
		s.lockoutObservers = map[*func(context.Context)]struct{}{}
	}
	s.lockoutObservers[&cb] = struct{}{}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.lockoutObservers, &cb)
	}
}

// resumeLockout takes the lockout of an earlier run. The duration is the one
// the lockout was given, whatever UserCodeTemporaryDisableTime is by now: a write of
// it changes no running lockout either. No alarm is sent a second time. Neither
// matter.js nor connectedhomeip keeps a lockout over a restart, see
// notes/parity/by_design.md BD-Matter-DoorLock-LockoutAcrossARestart.
func (s *DoorLockServer) resumeLockout(ctx context.Context, duration time.Duration) {
	s.mu.Lock()
	s.attempts.resume(duration)
	if s.follows {
		s.attempts.start(s)
	}
	s.mu.Unlock()
	s.tellLockout(ctx)
}

// shareAttempts has the server count in the record of another one from now on, but for
// a server with a running lockout of its own.
func (s *DoorLockServer) shareAttempts(ctx context.Context, other *attempts) {
	s.mu.Lock()
	switch own := s.attempts; {
	case other == own:
		s.mu.Unlock()
	case own.lockedOut():
		s.mu.Unlock()
		slog.DebugContext(ctx, "matter.doorlock.lockout_record_not_shared", slog.String("reason", "the server has a lockout of its own"))
	default:
		s.countInLocked(ctx, other)
	}
}

// countInLocked has the server count in the record other from now on. The caller holds
// mu, which is released.
func (s *DoorLockServer) countInLocked(ctx context.Context, other *attempts) {
	s.attempts.stop(s)
	s.attempts = other
	if s.follows {
		other.start(s)
	}
	s.mu.Unlock()
	s.lockoutChanged(ctx)
	s.tellLockout(ctx)
}

// tellLockout has every server of the record follow a lockout that began or ended.
// The caller holds no lock an observer could take.
func (s *DoorLockServer) tellLockout(ctx context.Context) {
	servers, told := s.record().toTell()
	if !told {
		return
	}
	if !slices.Contains(servers, s) {
		servers = append(servers, s)
	}
	for _, srv := range servers {
		srv.lockoutChanged(ctx)
	}
}

// lockoutChanged arms the timer for the end of the lockout, for the store's sake:
// whether a command is refused is read from the clock. Then it calls the observers.
func (s *DoorLockServer) lockoutChanged(ctx context.Context) {
	s.mu.Lock()
	s.armLockoutLocked(ctx)
	observers := slices.Collect(maps.Keys(s.lockoutObservers))
	s.mu.Unlock()
	for _, cb := range observers {
		(*cb)(ctx)
	}
}

// armLockoutLocked arms the timer of a started server anew. The caller holds mu.
func (s *DoorLockServer) armLockoutLocked(ctx context.Context) {
	s.lockoutTimer.stop()
	s.lockoutTimer = nil
	left := s.attempts.left()
	if left == 0 || !s.follows {
		return
	}
	t := &serverTimer{ctx: timerContext(ctx)}
	t.t = s.clock.AfterFunc(left, func() { s.goTimerAction(t, s.endLockout) }) //nolint:contextcheck // the action runs under t.ctx, the arming call's values (timerContext), never cancelled
	s.lockoutTimer = t
}

// endLockout is the timer's action.
func (s *DoorLockServer) endLockout(ctx context.Context) {
	s.mu.Lock()
	s.armLockoutLocked(ctx)
	s.mu.Unlock()
	s.tellLockout(ctx)
}

// startLockout is the server's start: the time of a lockout of an earlier run
// begins, one that passed while the server was closed ends.
func (s *DoorLockServer) startLockout(ctx context.Context) {
	s.mu.Lock()
	s.follows = true
	s.attempts.start(s)
	s.armLockoutLocked(ctx)
	s.mu.Unlock()
	s.tellLockout(ctx)
}

// closeLockoutLocked is the server's close, which ends no lockout. The caller holds
// mu.
func (s *DoorLockServer) closeLockoutLocked() {
	s.follows = false
	s.attempts.stop(s)
	s.lockoutTimer.stop()
	s.lockoutTimer = nil
}
