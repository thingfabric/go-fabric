// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package controller

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/controller/internal/timekeeper"
	"thingfabric.dev/go-fabric/controller/timesync"
	"thingfabric.dev/go-fabric/datatype"
)

// TestTimeServiceNodesParityMatterjsServer are the two cases of
// matterjs-server's packages/ws-controller/test/TimeSyncManagerTest.ts at
// 9df552b, by name, that look at a node's cluster.
func TestTimeServiceNodesParityMatterjsServer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		reports []bool // whether the node has the cluster, connection by connection
		want    int
	}{
		{"does not sync for a node without the TimeSynchronization cluster", []bool{false}, 0},
		{"unregisters the peer when re-registered without TimeSynchronization cluster", []bool{true, false}, 0},
		{"the control: a node with it", []bool{true}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var pushes atomic.Int32
				tm := &Time{keeper: timekeeper.New(timekeeper.Config{
					Clock: clock.System{}, Logger: slog.New(slog.DiscardHandler),
					Sync: func(context.Context, string) (timesync.Result, error) {
						pushes.Add(1)
						return timesync.Result{}, nil
					},
					Connected: func(string) bool { return true }, Deferred: func(string) bool { return false },
					Nodes: func() int { return 1 }, NextChange: func() (time.Duration, bool) { return 0, false },
				})}
				defer func() { _ = tm.close(context.Background()) }()
				for _, has := range c.reports {
					tm.follow("n", has)
				}
				time.Sleep(time.Hour)
				synctest.Wait()
				if got := int(pushes.Load()); got != c.want {
					t.Errorf("%d pushes, want %d", got, c.want)
				}
			})
		})
	}
}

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

// TestTimeCloseStopsObserving: a closed service takes no more of the nodes'
// changes.
func TestTimeCloseStopsObserving(t *testing.T) {
	t.Parallel()
	stopped := 0
	tm := &Time{keeper: timekeeper.New(timekeeper.Config{Clock: clock.System{}}), stops: []func(){func() { stopped++ }, func() { stopped++ }}}
	if err := tm.close(t.Context()); err != nil || stopped != 2 {
		t.Errorf("close: %v, %d observers stopped, want 2", err, stopped)
	}
}
