// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock

import (
	"context"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/clock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/timedstate"
)

// The auto-relock beyond the server that scheduled it ([contract.KeptState]).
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

// MatterKeptStates implements [contract.KeptStateKeeper]: the relock, and the lockout
// after wrong codes.
func (s *DoorLockServer) MatterKeptStates() []contract.KeptState {
	return []contract.KeptState{
		timedstate.Kept{State: &s.timed, Take: s.takeTimedState, Continue: s.continueTimedState},
		keptLockout{s},
	}
}

// takeTimedState is [timedstate.Kept.Take].
func (s *DoorLockServer) takeTimedState(ctx context.Context, late func(ctx context.Context, state timedstate.Taken)) timedstate.Taken {
	s.timed.PassTo(late)
	return s.takeTimed(ctx)
}

// takeTimed stops a relock and takes what it had left.
func (s *DoorLockServer) takeTimed(ctx context.Context) timedstate.Taken {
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
	if state := s.takeTimed(ctx); state != (timedstate.Taken{}) {
		late(ctx, state)
	}
}

// operationKey marks the context of a running operation of the server it holds: a
// host that closes the server from inside its port is not waited for.
type operationKey struct{}

// ModuleRequestKey marks the key for hostcall.Enter.
func (operationKey) ModuleRequestKey() {}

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

// continueTimedState is [timedstate.Kept.Continue]. A running relock
// goes on whatever LockState says: a lock told to open a moment ago may still read
// Locked, and the relock asks when it is due.
func (s *DoorLockServer) continueTimedState(ctx context.Context, state timedstate.Taken) {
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
// command or the start has just stated ([DoorLockServer.judgeLocked]). The lock is
// asked without mu: a source is the host's. Of several questions at once only the one
// asked last is judged, so an older answer that comes late changes nothing; one from
// before a relock was armed or stopped is asked for again.
func (s *DoorLockServer) lockStateReported(ctx context.Context) {
	if !s.followsState() {
		return
	}
	s.mu.Lock()
	for {
		s.asked++
		asked, armed := s.asked, s.autoRelock
		s.mu.Unlock()
		state, known := s.lockState()
		s.mu.Lock()
		if s.asked != asked {
			break
		}
		if s.autoRelock == armed {
			if known {
				s.judgeLocked(ctx, state)
			}
			break
		}
	}
	s.mu.Unlock()
	s.timed.Tell(ctx)
}

// followsState reports that the state of the lock matters to a relock: one is kept,
// or the lock has the attribute that starts one at every unlock.
func (s *DoorLockServer) followsState() bool {
	_, serves := s.Value(lockdef.AttrAutoRelockTime)
	return serves || s.timed.Duration() != 0
}

// judgeLocked follows a known state of the lock. Two rules are connectedhomeip's:
// Locked, by whatever path, ends the relock and the kept duration, and every unlock
// starts AutoRelockTime (SetLockState, src/app/clusters/door-lock-server/DoorLockCluster.cpp:666-672,
// and ScheduleAutoRelock, :688-694, at 043d5633). NotFullyLocked starts nothing and
// ends nothing, as there (:649-654). In matter.js only a command starts a relock, and a Locked the
// application sets does not end it (#scheduleAutoRelock, #autoRelock,
// DoorLockServer.ts:956-972 at 2fc8945be).
//
// The rest is this module's own. What counts is the change from the state seen last:
// a repeated Unlocked does not start the time anew, as a host may report its state at
// every poll and the door would never lock. While a relock runs no report starts
// another, so a command keeps its own time. Unlatched starts one too, since an
// unlatched door is open. And a Locked from before the unlock does not end the relock,
// as the lock was not seen open since it was scheduled. After a start a kept duration
// comes first, in NotFullyLocked as well. See notes/parity/by_design.md
// BD-chip-DoorLock-EveryUnlockRelocks. The caller holds mu.
func (s *DoorLockServer) judgeLocked(ctx context.Context, state lockdef.LockStateEnum) {
	waiting, seen := s.timed.Waiting(), s.seen
	if !s.served && waiting > 0 { // a placeholder, perhaps
		return
	}
	if state == lockdef.LockStateNotFullyLocked && waiting == 0 {
		return
	}
	s.seen = &state
	switch {
	case state == lockdef.LockStateLocked:
		if waiting > 0 || seen != nil && *seen != lockdef.LockStateLocked {
			s.stopAutoRelockLocked()
			s.timed.Drop()
		}
	case waiting > 0:
		s.timed.Resume()
		s.armAutoRelockLocked(ctx, waiting)
		s.seen = &state
	case s.served && s.autoRelock == nil && (seen == nil || *seen != state):
		if d := s.autoRelockTime(); d > 0 {
			s.timed.Drop() // of a relock the hardware refused
			s.timed.Continue(timedstate.Taken{Duration: d, Running: true, Remaining: d, Late: true})
			s.armAutoRelockLocked(ctx, d)
			s.seen = &state
		}
	}
}

// followSource hears the Source's changes while the server is served. A Source that
// tells none is asked at the start and after a command only. The lock is asked on
// another goroutine: the host may tell the change under the lock its answer takes. It
// tells one only once the new state can be read: nobody asks again.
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
		if !s.followsState() {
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
