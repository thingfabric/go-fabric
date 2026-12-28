// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/controller/timesync"
	"thingfabric.dev/go-fabric/datatype"
)

// sleeper is a node that wakes after a while, or does not.
type sleeper struct {
	clk  *clocktest.Fake
	err  error
	sent []uint64
}

func (s *sleeper) AwaitAwake(context.Context) error {
	s.clk.Advance(6 * time.Hour)
	return s.err
}

func (s *sleeper) Invoke(_ context.Context, _ datatype.EndpointNumber, req spec.RequestPayload, _ client.InvokeOptions) (client.Result, error) {
	if utc, ok := req.(tsdef.SetUtcTimeRequest); ok {
		s.sent = append(s.sent, utc.UtcTime)
	}
	return client.Result{}, nil
}

// TestTimeOfASleepingNode: the time a node gets is that of its waking, not
// of the call; one that does not wake is sent nothing.
func TestTimeOfASleepingNode(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	none := func() timesync.Target { return timesync.Target{} }
	s := &sleeper{clk: clocktest.New(start)}
	tm := &Time{src: timesync.Source{Clock: s.clk}}
	want, _ := clock.MatterMicros(start.Add(6 * time.Hour))
	if _, err := tm.syncAwake(t.Context(), s, none); err != nil || len(s.sent) != 1 || s.sent[0] != want {
		t.Errorf("sent %v, %v, want %d", s.sent, err, want)
	}
	s.err = errors.New("asleep")
	if _, err := tm.syncAwake(t.Context(), s, none); !errors.Is(err, s.err) || len(s.sent) != 1 {
		t.Errorf("a node that does not wake: %v, sent %v", err, s.sent)
	}
}

// TestTimeSourceFloor: the floor is the later of the host's and the root
// certificate's start; the clock is the controller's when the host names
// none.
func TestTimeSourceFloor(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	authority, err := ca.New(t.Context(), ca.Config{Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	fabric, err := commissioner.NewFabric(t.Context(), authority, commissioner.FabricConfig{FabricID: 1, RootNodeID: 1})
	if err != nil {
		t.Fatal(err)
	}
	c := &Controller{clock: clk, fabric: fabric}
	nb := c.fabric.NotBefore()
	if ago := clk.Now().Sub(nb); ago < 364*24*time.Hour || ago > 367*24*time.Hour {
		t.Fatalf("the root certificate starts at %s, want a year before its issue", nb)
	}
	later := nb.Add(time.Hour)
	for floor, want := range map[time.Time]time.Time{{}: nb, nb.Add(-time.Hour): nb, later: later} {
		if got := c.timeSource(timesync.Source{Floor: floor}); !got.Floor.Equal(want) || got.Clock != c.clock {
			t.Errorf("floor %s: %+v, want %s and the controller's clock", floor, got, want)
		}
	}
}
