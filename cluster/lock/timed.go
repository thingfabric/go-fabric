// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock

import (
	"context"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/observe"
)

// The auto-relock beyond the server that scheduled it ([contract.TimedStateKeeper]).
// UnlockWithTimeout and AutoRelockTime are one case: the duration kept is the one
// the running relock was given.
//
// After a start the lock is never moved at once: the whole time runs anew, as
// connectedhomeip has it for AutoRelockTime, since what was left cannot be told
// after a reboot and an unlocked door is not to stay so (Startup,
// src/app/clusters/door-lock-server/DoorLockCluster.cpp:981-988 at 043d5633). This
// module has a reason of its own besides: somebody may have locked and unlocked it
// by hand while the node was down, and a bolt thrown seconds later meets an open
// door. The door's position is not looked at, here or at any other relock.

// MatterKeptDuration implements [contract.TimedStateKeeper].
func (s *DoorLockServer) MatterKeptDuration() time.Duration { return s.timed.Duration() }

// OnMatterKeptDuration implements [contract.TimedStateKeeper].
func (s *DoorLockServer) OnMatterKeptDuration(cb func(ctx context.Context)) (unsubscribe func()) {
	return s.timed.Observe(cb)
}

// MatterTakeTimedState implements [contract.TimedStateKeeper].
func (s *DoorLockServer) MatterTakeTimedState(ctx context.Context, late func(ctx context.Context, state contract.TimedState)) contract.TimedState {
	s.timed.PassTo(late)
	return s.takeTimed(ctx)
}

// takeTimed stops a relock and takes what it had left.
func (s *DoorLockServer) takeTimed(ctx context.Context) contract.TimedState {
	defer s.timed.Tell(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeTimedLocked()
	return s.timed.Take(clock.MonotonicOf(s.clock))
}

// passTimed gives a relock scheduled after the server's state was taken to the one
// in its place. The caller holds no lock.
func (s *DoorLockServer) passTimed(ctx context.Context) {
	late := s.timed.PassesTo()
	if late == nil {
		return
	}
	if state := s.takeTimed(ctx); state != (contract.TimedState{}) {
		late(ctx, state)
	}
}

// operationKey marks the context of a running operation of the server it holds: a
// host that closes the server from inside its port is not waited for.
type operationKey struct{}

func (s *DoorLockServer) operation(ctx context.Context) context.Context {
	return context.WithValue(ctx, operationKey{}, s)
}

// awaitOperation waits for the running operation until ctx ends at most, and records
// the relock it scheduled. One that runs on gives its relock away by itself
// ([DoorLockServer.passTimed]).
func (s *DoorLockServer) awaitOperation(ctx context.Context) error {
	if err := s.op.LockContext(ctx); err != nil {
		return fmt.Errorf("lock: close behind a running operation: %w", err)
	}
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeTimedLocked()
	return nil
}

// MatterContinueTimedState implements [contract.TimedStateKeeper]. A running relock
// goes on whatever LockState says: a lock told to open a moment ago may still read
// Locked, and the relock asks when it is due.
func (s *DoorLockServer) MatterContinueTimedState(ctx context.Context, state contract.TimedState) {
	s.mu.Lock()
	if s.timed.Continue(state) && state.Running {
		s.armAutoRelockLocked(ctx, max(state.Remaining, 0))
	}
	s.mu.Unlock()
	s.timed.Tell(ctx)
	s.lockStateReported(ctx)
	s.passTimed(ctx) // replaced as well meanwhile
}

// closeTimedLocked stops the auto-relock for the server's close. The caller holds mu.
func (s *DoorLockServer) closeTimedLocked() {
	var ends *time.Duration
	if s.autoRelock != nil {
		ends = &s.autoRelock.ends
	}
	s.timed.Close(ends)
	s.stopAutoRelockLocked()
}

// lockStateReported brings the relock in line with LockState, which the host, a
// command or the start has just stated. A waiting one starts once the lock is known
// not to be locked, jammed included, and goes when it is locked. One that runs ends,
// with its timer and the kept duration, when the lock is locked by whatever path: the
// time was for the unlock before, and would throw the bolt on a later one. matter.js
// only looks at the state when the time is over (#autoRelock, DoorLockServer.ts:969-972
// at 2fc8945be); connectedhomeip cancels the relock as here (SetLockState,
// src/app/clusters/door-lock-server/DoorLockCluster.cpp:666-672 at 043d5633). See
// notes/parity/by_design.md BD-chip-DoorLock-LockingEndsTheRelock.
//
// A Locked that is still the state from before the unlock does not count: it ends
// the relock only after the lock was seen open since the relock was scheduled
// (opened). A Source is asked anew at every report, so a late or repeated one brings
// its present state. Without a Source LockState is open once the hardware's call
// returned, and a Locked told before that changes nothing; one told after it is the
// lock's new state.
func (s *DoorLockServer) lockStateReported(ctx context.Context) {
	if s.timed.Duration() == 0 {
		return
	}
	// The lock is asked without mu: a source is the host's. An answer from before a
	// relock was armed or stopped is asked for again.
	s.mu.Lock()
	for {
		armed := s.autoRelock
		s.mu.Unlock()
		locked, known := s.lockState()
		s.mu.Lock()
		if s.autoRelock == armed {
			if known {
				s.judgeLocked(ctx, locked)
			}
			break
		}
	}
	s.mu.Unlock()
	s.timed.Tell(ctx)
}

// judgeLocked is [DoorLockServer.lockStateReported] with the state known. The
// caller holds mu.
func (s *DoorLockServer) judgeLocked(ctx context.Context, locked bool) {
	waiting := s.timed.Waiting()
	switch {
	case waiting > 0 && !s.served: // a placeholder, perhaps
	case locked && (waiting > 0 || s.opened):
		s.stopAutoRelockLocked()
		s.timed.Drop()
	case locked:
	case waiting > 0:
		s.timed.Resume()
		s.armAutoRelockLocked(ctx, waiting)
		s.opened = true
	default:
		s.opened = true
	}
}

// followSource hears the Source's changes while the server is served. A Source that
// tells none is asked at the start only. The lock is asked on another goroutine:
// the host may tell the change under the lock its answer takes.
func (s *DoorLockServer) followSource() {
	n, ok := s.src.(contract.ChangeNotifier)
	if !ok || n == nil {
		return
	}
	s.mu.Lock()
	follows := s.stopSource != nil
	s.mu.Unlock()
	if follows {
		return
	}
	stop := n.OnMatterValueChanged(func(ctx context.Context) {
		if s.timed.Duration() == 0 {
			return
		}
		ctx = timerContext(ctx)
		go observe.Contain(nil, "matter.doorlock.panic", "lock_state", func() { s.lockStateReported(ctx) })
	})
	s.mu.Lock()
	if s.stopSource == nil && s.served {
		s.stopSource, stop = stop, nil
	}
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
}
