// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package timedstate_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/timedstate"
)

// foreign is the timed state of a host's own server.
type foreign struct {
	contract.KeptState
	restored []string
}

func (f *foreign) Restore(_ context.Context, value string) error {
	f.restored = append(f.restored, value)
	return nil
}

// TestKeptHandOver: what a closed server had, and what a late command leaves, goes to
// who has the place then: with the time left to a server of the module, as the whole
// duration to another one, waiting once the bridge stopped, and nowhere without one.
func TestKeptHandOver(t *testing.T) {
	t.Parallel()
	had := timedstate.Taken{Duration: whole, Running: true, Remaining: time.Second}
	var late func(ctx context.Context, state timedstate.Taken)
	kept := timedstate.Kept{State: &timedstate.State{}, Take: func(_ context.Context, l func(context.Context, timedstate.Taken)) timedstate.Taken {
		late = l
		return had
	}}
	var continued []timedstate.Taken
	own := timedstate.Kept{State: &timedstate.State{}, Continue: func(_ context.Context, s timedstate.Taken) { continued = append(continued, s) }}
	other := &foreign{}
	var next contract.KeptState = own
	running := true
	kept.HandOver(t.Context(), func() (contract.KeptState, bool) { return next, running })
	late(t.Context(), had)
	running = false
	late(t.Context(), had)
	next = other
	late(t.Context(), had)
	late(t.Context(), timedstate.Taken{})
	next = nil
	late(t.Context(), had)
	wantLate, wantStopped := had, had
	wantLate.Late, wantStopped.Late, wantStopped.Running = true, true, false
	if want := []timedstate.Taken{had, wantLate, wantStopped}; !slices.Equal(continued, want) {
		t.Errorf("continued %+v, want %+v", continued, want)
	}
	if want := []string{whole.String()}; !slices.Equal(other.restored, want) {
		t.Errorf("another server was given %q, want %q", other.restored, want)
	}
	kept.Drop(t.Context())
	late(t.Context(), had)
	if len(continued) != 3 {
		t.Error("a dropped time was passed on")
	}
}

// TestKeptValue: the stored form is read back, and nothing else is.
func TestKeptValue(t *testing.T) {
	t.Parallel()
	var got []timedstate.Taken
	kept := timedstate.Kept{State: &timedstate.State{}, Continue: func(_ context.Context, s timedstate.Taken) { got = append(got, s) }}
	if kept.Kind() != contract.KeptTimed || kept.Value() != "" {
		t.Errorf("kind %q, value %q of no state", kept.Kind(), kept.Value())
	}
	told := 0
	stop := kept.OnChange(func(context.Context) { told++ })
	kept.State.Command(whole)
	kept.State.Tell(t.Context())
	stop()
	if told != 1 {
		t.Errorf("told %d times of one change", told)
	}
	if err := kept.Restore(t.Context(), kept.Value()); err != nil || !slices.Equal(got, []timedstate.Taken{{Duration: whole}}) {
		t.Errorf("restored %+v, %v", got, err)
	}
	for _, v := range []string{"", "0s", "-1s", "soon"} {
		if err := kept.Restore(t.Context(), v); err == nil {
			t.Errorf("%q was restored", v)
		}
	}
}
