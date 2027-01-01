// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package timedstate is what a cluster server keeps of a state a command limited
// in time, beside the timer that ends it: the part of a
// [contract.TimedStateKeeper] the servers share.
//
// The timer is the server's. A [State] says how long the state was given, whether
// a start still has to find out if it holds, and what a closed server had left.
package timedstate

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/contract"
)

// State is the kept part of a server's timed state; the zero value keeps
// nothing. Its lock is taken last: a server calls it with its own held, but for
// [State.Tell], which calls the observers.
type State struct {
	mu sync.Mutex
	// duration is the whole time of the state, zero for none.
	duration time.Duration
	// waiting: the duration is of a server that ended, and whether the state
	// still holds is not known yet. resumed: it was, and the time runs anew.
	waiting, resumed bool
	// commanded: a command has decided since the server was made or closed.
	commanded bool
	// cut: the time was running when the server closed; ends is when it runs
	// out, a reading of the server's monotonic clock.
	cut  bool
	ends time.Duration
	// cutResumed is resumed of the time that was cut.
	cutResumed bool

	// late takes what a server limits after its state was taken.
	late func(ctx context.Context, state contract.TimedState)

	changed   bool
	observers map[uint64]func(ctx context.Context)
	next      uint64
}

// Duration is the kept duration, zero for none.
func (s *State) Duration() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.duration
}

// Waiting is the duration of a state that waits for the device's state to be
// known; zero for none.
func (s *State) Waiting() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.waiting {
		return 0
	}
	return s.duration
}

// Resumed reports that the time that runs, or ran last, is one a start gave anew.
func (s *State) Resumed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resumed
}

// Command records what a command left: a state limited to d, or none for zero.
func (s *State) Command(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keepLocked(d)
	s.commanded, s.waiting, s.resumed, s.cut = true, false, false, false
}

// Resume records that the waiting duration runs from now on.
func (s *State) Resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waiting, s.resumed, s.cut = false, true, false
}

// Restate changes the duration of a state that is kept.
func (s *State) Restate(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.duration != 0 {
		s.keepLocked(d)
	}
}

// Drop keeps nothing any longer: the state ended.
func (s *State) Drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keepLocked(0)
	s.waiting, s.cut = false, false
}

// WaitAgain lets a resumed state whose end the device refused wait for its state
// once more. One that no start resumed stays as it is.
func (s *State) WaitAgain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resumed && s.duration != 0 {
		s.waiting, s.resumed = true, false
	}
}

// Close records the server's close. ends is when a running time runs out, nil
// for none running; a repeated close passes nil. What is kept waits for the next
// start, and nobody is told: it stays stored.
func (s *State) Close(ends *time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ends != nil {
		s.cut, s.ends, s.cutResumed = true, *ends, s.resumed
	}
	s.waiting, s.resumed, s.commanded = s.duration != 0, false, false
}

// Start records that the server is served: what its last close cut short is no
// server's any longer, and nothing is passed on.
func (s *State) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cut, s.late = false, nil
}

// PassTo has what the server limits from now on given to late until
// [State.Start]: the server was closed and its state taken. nil is nobody.
func (s *State) PassTo(late func(ctx context.Context, state contract.TimedState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.late = late
}

// PassesTo is the function of [State.PassTo].
func (s *State) PassesTo() (late func(ctx context.Context, state contract.TimedState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.late
}

// Take returns what a closed server had, now read on its clock, and keeps
// nothing of it.
func (s *State) Take(now time.Duration) contract.TimedState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := contract.TimedState{Duration: s.duration, Running: s.cut}
	if s.cut {
		out.Remaining, out.Resumed = s.ends-now, s.cutResumed
	}
	s.keepLocked(0)
	s.waiting, s.cut, s.commanded = false, false, false
	return out
}

// Continue takes over state and reports whether the server is to act on it: not
// when a command has decided already, but for a late state beside none, nor for a state with nothing in it. A
// state that was not running waits.
func (s *State) Continue(state contract.TimedState) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if (s.commanded && (!state.Late || s.duration != 0)) || (!state.Running && state.Duration <= 0) {
		return false
	}
	s.keepLocked(max(state.Duration, 0))
	s.waiting, s.resumed, s.cut = !state.Running, state.Running && state.Resumed, false
	return true
}

func (s *State) keepLocked(d time.Duration) {
	s.changed = s.changed || d != s.duration
	s.duration = d
}

// Observe implements OnMatterKeptDuration.
func (s *State) Observe(fn func(ctx context.Context)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.observers == nil {
		s.observers = map[uint64]func(context.Context){}
	}
	id := s.next
	s.next++
	s.observers[id] = fn
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.observers, id)
	}
}

// Tell calls the observers when the duration changed since the last call. The
// caller holds no lock an observer could take; each reads the duration itself, so
// two calls at once tell the same.
func (s *State) Tell(ctx context.Context) {
	s.mu.Lock()
	if !s.changed {
		s.mu.Unlock()
		return
	}
	s.changed = false
	tell := make([]func(context.Context), 0, len(s.observers))
	for _, id := range slices.Sorted(maps.Keys(s.observers)) {
		tell = append(tell, s.observers[id])
	}
	s.mu.Unlock()
	for _, fn := range tell {
		fn(ctx)
	}
}
