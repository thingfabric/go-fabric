// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff

import (
	"context"
	"maps"
	"time"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
)

// The timed on beyond the server that counts it down ([contract.TimedStateKeeper]):
// the duration kept is the OnTime an OnWithTimedOff, or a write during its
// countdown, set last. OffWaitTime goes with the server: it guards the time after
// an off against a sensor, and no device stays in a state for want of it.

// MatterKeptDuration implements [contract.TimedStateKeeper].
func (s *Server) MatterKeptDuration() time.Duration { return s.timed.Duration() }

// OnMatterKeptDuration implements [contract.TimedStateKeeper].
func (s *Server) OnMatterKeptDuration(cb func(ctx context.Context)) (unsubscribe func()) {
	return s.timed.Observe(cb)
}

// MatterTakeTimedState implements [contract.TimedStateKeeper]. While an operation
// still runs there is nothing to take yet: its end passes on what it left.
func (s *Server) MatterTakeTimedState(ctx context.Context, late func(ctx context.Context, state contract.TimedState)) contract.TimedState {
	s.timed.PassTo(late)
	return s.takeTimed(ctx)
}

// takeTimed stops a countdown and takes what it had left, unless an operation has
// the queue.
func (s *Server) takeTimed(ctx context.Context) contract.TimedState {
	if !s.op.TryLock() {
		return contract.TimedState{}
	}
	defer s.timed.Tell(ctx)
	defer s.op.Unlock()
	s.quiesceLocked(ctx)
	return s.timed.Take(s.clock.Monotonic())
}

// passTimed gives what an operation left, after the server's state was taken, to
// the server in its place. The caller has let go of the queue.
func (s *Server) passTimed(ctx context.Context) {
	late := s.timed.PassesTo()
	if late == nil {
		return
	}
	if state := s.takeTimed(ctx); state != (contract.TimedState{}) {
		late(ctx, state)
	}
}

// MatterContinueTimedState implements [contract.TimedStateKeeper]. A running time
// shows in OnTime as what is left of it, one that has run out as its last tenth of
// a second.
func (s *Server) MatterContinueTimedState(ctx context.Context, state contract.TimedState) {
	_ = s.queued(ctx, func() error { // only ctx's end: the time goes with the caller
		if !s.timed.Continue(state) {
			return nil
		}
		if !s.lighting { // the device was declared anew, without the feature
			s.timed.Drop()
			return nil
		}
		if state.Running {
			s.countDown(ctx, state.Remaining)
		}
		return nil
	})
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if started {
		_ = s.resumeTimed(ctx) // as above
	}
}

// resumeTimed gives a waiting duration its time again if the device is on. Off
// drops it, whoever said so: the host, the stored OnOff or StartUpOnOff. So does a
// StartUpOnOff that is not null, whose On is the state the device is to start in
// and no rest of an earlier command.
func (s *Server) resumeTimed(ctx context.Context) error {
	if s.timed.Waiting() == 0 {
		return nil
	}
	return s.queued(ctx, func() error {
		d := s.timed.Waiting() // a command may have been quicker
		mode, _ := s.srv.Value(onoffdef.AttrStartUpOnOff)
		switch ends := !s.OnOff() || s.startUp && mode != nil; {
		case d > 0 && ends:
			s.timed.Drop()
			s.store(ctx, s.timesOf(0))
		case d > 0:
			s.timed.Resume()
			s.countDown(ctx, d)
		}
		return nil
	})
}

// countDown starts the timed on with d left. The caller holds s.op.
func (s *Server) countDown(ctx context.Context, d time.Duration) {
	st := s.timesOf(tenths(d))
	st.timedOnRunning = true
	s.commit(ctx, st)
}

// timesOf is the server's state with this OnTime and no OffWaitTime. The caller
// holds s.op.
func (s *Server) timesOf(onTime uint16) state {
	st := s.load()
	st.onTime, st.offWaitTime, st.continues = onTime, 0, true
	return st
}

// tenths is d as an OnTime that counts down: at least one, less than [hold].
func tenths(d time.Duration) uint16 {
	n := (d + tickPeriod - 1) / tickPeriod
	return uint16(min(max(n, 1), hold-1)) //nolint:gosec // 1 ≤ n < 0xFFFF
}

// keepTimed brings the kept duration in line with st, which an operation leaves:
// none when no time runs, a new one when the operation stated it. An On during a
// timed on leaves the countdown, and the duration with it. The caller holds s.op.
func (s *Server) keepTimed(st state) {
	switch {
	case st.continues:
	case !st.timedOnRunning && st.counting:
		s.timed.Drop()
	case !st.timedOnRunning:
		s.timed.Command(0)
	case st.limits:
		s.timed.Command(time.Duration(st.onTime) * tickPeriod)
	case !st.counting:
		s.timed.Command(s.timed.Duration())
	}
}

// restateTimed follows a controller's write of OnTime: it changes the time of a
// countdown, or ends it. The caller holds s.op.
func (s *Server) restateTimed() {
	switch {
	case s.timed.Waiting() > 0:
	case s.timedOn.running:
		s.timed.Restate(time.Duration(s.uint16Value(onoffdef.AttrOnTime)) * tickPeriod)
	default:
		s.timed.Drop()
	}
}

// endsResumed is a host's values with OnTime at 0 when they switch the device off
// in a time a start gave anew: that time was for the state the host now says has
// ended. A command's own countdown goes on under a host's off, as in matter.js,
// where a write of the state moves no timer. The caller holds s.mu.
func (s *Server) endsResumed(values map[datatype.AttributeID]any) map[datatype.AttributeID]any {
	on, ok := values[onoffdef.AttrOnOff].(bool)
	if !ok || on || !s.timed.Resumed() {
		return values
	}
	out := maps.Clone(values)
	out[onoffdef.AttrOnTime] = uint16(0)
	return out
}

// hostSetTimed follows a host's stored values: an off ends the kept duration, an on
// starts one that waits, and an OnTime changes it. The caller holds s.mu, and Set
// never waits for the queue, so the start is another goroutine's.
func (s *Server) hostSetTimed(ctx context.Context, values map[datatype.AttributeID]any) {
	if s.timed.Duration() == 0 {
		return
	}
	_, switched := values[onoffdef.AttrOnOff]
	_, timed := values[onoffdef.AttrOnTime]
	onTime := s.uint16Value(onoffdef.AttrOnTime)
	switch waits := s.timed.Waiting() > 0; {
	case waits && !s.started: // the start asks
	case switched && !s.OnOff():
		s.timed.Drop()
	case switched && waits:
		go observe.Contain(nil, "matter.onoff.panic", "resume", func() { _ = s.resumeTimed(ctx) })
	case timed && !waits && onTime != 0 && onTime != hold:
		s.timed.Restate(time.Duration(onTime) * tickPeriod)
	}
}

// closeTimed records what a running countdown has left. The caller holds s.op.
func (s *Server) closeTimed() {
	s.mu.Lock()
	s.started = false
	onTime := s.uint16Value(onoffdef.AttrOnTime)
	s.mu.Unlock()
	if !s.load().timedOnRunning || onTime == 0 || onTime == hold {
		s.timed.Close(nil)
		return
	}
	ends := s.timedOn.due + time.Duration(onTime-1)*tickPeriod
	s.timed.Close(&ends)
}
