// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package timedstate_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/timedstate"
)

const whole = 30 * time.Second

// TestStateAcrossAClose: a running state is taken with what it has left, once; a
// state nobody takes waits for the next start.
func TestStateAcrossAClose(t *testing.T) {
	t.Parallel()
	var s timedstate.State
	s.Command(whole)
	ends := 40 * time.Second
	s.Close(&ends)
	s.Close(nil) // a repeated close keeps what the first one read
	if got := s.Waiting(); got != whole {
		t.Errorf("%v waits after the close, want %v", got, whole)
	}
	if got, want := s.Take(25*time.Second), (contract.TimedState{Duration: whole, Running: true, Remaining: 15 * time.Second}); got != want {
		t.Errorf("taken %+v, want %+v", got, want)
	}
	if got := s.Take(25 * time.Second); got != (contract.TimedState{}) {
		t.Errorf("taken twice: %+v", got)
	}
}

// TestStateContinue: a state is taken over unless a command was quicker, and waits
// unless it runs.
func TestStateContinue(t *testing.T) {
	t.Parallel()
	waits := contract.TimedState{Duration: whole}
	for name, c := range map[string]struct {
		before   func(*timedstate.State)
		state    contract.TimedState
		taken    bool
		duration time.Duration
		waiting  time.Duration
	}{
		"waiting":         {nil, waits, true, whole, whole},
		"running":         {nil, contract.TimedState{Duration: whole, Running: true, Remaining: time.Second}, true, whole, 0},
		"run out":         {nil, contract.TimedState{Duration: whole, Running: true, Remaining: -time.Second}, true, whole, 0},
		"nothing":         {nil, contract.TimedState{}, false, 0, 0},
		"negative":        {nil, contract.TimedState{Duration: -1}, false, 0, 0},
		"after a command": {func(s *timedstate.State) { s.Command(0) }, waits, false, 0, 0},
		"late after a command": {
			func(s *timedstate.State) { s.Command(0) },
			contract.TimedState{Duration: whole, Running: true, Remaining: whole, Late: true},
			true, whole, 0,
		},
		"late beside a command's own": {
			func(s *timedstate.State) { s.Command(time.Minute) },
			contract.TimedState{Duration: whole, Running: true, Remaining: whole, Late: true},
			false, time.Minute, 0,
		},
		"after a close": {func(s *timedstate.State) { s.Command(0); s.Close(nil) }, waits, true, whole, whole},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var s timedstate.State
			if c.before != nil {
				c.before(&s)
			}
			if got := s.Continue(c.state); got != c.taken || s.Duration() != c.duration || s.Waiting() != c.waiting {
				t.Errorf("taken %t, %v kept, %v waits; want %t, %v, %v", got, s.Duration(), s.Waiting(), c.taken, c.duration, c.waiting)
			}
		})
	}
}

// TestStateWaitAgain: only a state a start resumed waits once more.
func TestStateWaitAgain(t *testing.T) {
	t.Parallel()
	var s timedstate.State
	s.Command(whole)
	s.WaitAgain()
	if got := s.Waiting(); got != 0 {
		t.Errorf("a command's own state waits: %v", got)
	}
	s.Close(nil)
	s.Resume()
	if s.Waiting() != 0 || !s.Resumed() {
		t.Errorf("after Resume: %v waits, resumed %t", s.Waiting(), s.Resumed())
	}
	s.WaitAgain()
	if got := s.Waiting(); got != whole {
		t.Errorf("%v waits, want %v", got, whole)
	}
}

// TestStateTell: observers hear of each change once, and of nothing else.
func TestStateTell(t *testing.T) {
	t.Parallel()
	var s timedstate.State
	s.Observe(nil)()
	told := 0
	unsubscribe := s.Observe(func(context.Context) { told++ })
	step := func(what string, want int, do func()) {
		t.Helper()
		do()
		s.Tell(t.Context())
		if told != want {
			t.Errorf("%s: told %d times, want %d", what, told, want)
		}
	}
	step("nothing kept to change", 0, func() { s.Restate(whole); s.Drop() })
	step("a command", 1, func() { s.Command(whole) })
	step("the same again", 1, func() { s.Command(whole) })
	step("another duration", 2, func() { s.Restate(time.Second) })
	step("a close", 2, func() { s.Close(nil) })
	step("the end", 3, s.Drop)
	unsubscribe()
	step("after the unsubscribe", 3, func() { s.Command(whole) })
}

// TestStatePassesOnUntilAStart: what a taken server limits goes to late, until the
// server is started again, which also ends the time its close cut short.
func TestStatePassesOnUntilAStart(t *testing.T) {
	t.Parallel()
	var s timedstate.State
	passed := 0
	s.PassTo(func(context.Context, contract.TimedState) { passed++ })
	if late := s.PassesTo(); late != nil {
		late(t.Context(), contract.TimedState{})
	}
	if passed != 1 {
		t.Errorf("passed on %d times, want once", passed)
	}
	s.Command(whole)
	s.Close(new(whole))
	s.Start()
	if s.PassesTo() != nil {
		t.Error("passes on after the start")
	}
	if got, want := s.Take(0), (contract.TimedState{Duration: whole}); got != want {
		t.Errorf("taken %+v, want %+v", got, want)
	}
}
