// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/restticker"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestEngineIdlesWithoutSubscriptions: the engine holds no timer while there
// is no subscription, ticks from the admission of one, and rests again once
// the last has closed.
func TestEngineIdlesWithoutSubscriptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Unix(1_700_000_000, 0))
		reports := 0
		m := NewManager(Config{Version: versiontest.Profile(), Clock: clk, TickInterval: time.Second}, nil)
		m.SetReportSender(func(context.Context, *Subscription, Report) {
			reports++
		})
		armed := func(step string, want int) {
			t.Helper()
			synctest.Wait()
			if got := clk.Pending(); got != want {
				t.Errorf("%s: %d timers armed, want %d", step, got, want)
			}
		}
		m.Start(t.Context())
		armed("started", 0)
		for range 2 {
			path := im.ConcreteAttributePath{Endpoint: 1, Cluster: 6}
			sub, err := m.Subscribe(SubscribeArgs{FabricIndex: 1, SessionID: 1, MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{path}})
			if err != nil {
				t.Fatal(err)
			}
			armed("subscribed", 1)
			before := reports
			m.OnAttributeChanged(path)
			clk.Advance(time.Second)
			synctest.Wait()
			if reports != before+1 {
				t.Errorf("%d reports after a change and a tick, want 1", reports-before)
			}
			if err := m.Close(sub.ID); err != nil {
				t.Fatal(err)
			}
			clk.Advance(restticker.MaxRest)
			armed("closed", 0)
		}
		m.Stop()
		if _, err := m.Subscribe(SubscribeArgs{FabricIndex: 1, SessionID: 1, MaxIntervalCeiling: 60}); err == nil {
			armed("subscribed after the stop", 0)
		}
	})
}

// TestEngineRestsUntilSomethingIsDue: with a subscription that owes nothing
// the engine's next tick is the send interval's, a change brings it to the
// next one of the grid, and one that waits for MinIntervalFloor or a deferral
// to its end.
func TestEngineRestsUntilSomethingIsDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Unix(1_700_000_000, 0))
		var at []time.Duration
		m := NewManager(Config{Version: versiontest.Profile(), Clock: clk, TickInterval: 250 * time.Millisecond}, nil)
		m.SetReportSender(func(context.Context, *Subscription, Report) {
			at = append(at, clk.Monotonic())
		})
		path := im.ConcreteAttributePath{Endpoint: 1, Cluster: 6}
		if _, err := m.Subscribe(SubscribeArgs{FabricIndex: 1, SessionID: 1, MinIntervalFloor: 1, MaxIntervalCeiling: 5, AttributePaths: []im.ConcreteAttributePath{path}}); err != nil {
			t.Fatal(err)
		}
		m.Start(t.Context())
		defer m.Stop()
		next := func(step string, want time.Duration) {
			t.Helper()
			synctest.Wait()
			if armed := clk.Armed(); len(armed) != 1 || armed[0] != want {
				t.Errorf("%s: armed %v, want %v", step, armed, want)
			}
		}
		next("owing nothing", 4*time.Second) // 0.8 of the ceiling
		clk.Advance(1100 * time.Millisecond)
		m.OnAttributeChanged(path)
		next("a change past the floor", 150*time.Millisecond)
		clk.Advance(150 * time.Millisecond)
		synctest.Wait()
		m.OnAttributeChanged(path)
		clk.Advance(250 * time.Millisecond)
		next("a change inside the floor", 750*time.Millisecond)
		m.DeferReports(map[datatype.EndpointNumber]bool{1: true}, 2*time.Second)
		clk.Advance(250 * time.Millisecond)
		next("deferred", 1750*time.Millisecond)
		clk.Advance(1750 * time.Millisecond)
		synctest.Wait()
		clk.Advance(250 * time.Millisecond) // a report under way is asked again at the next tick
		next("reported after the deferral", 3750*time.Millisecond)
		if want := []time.Duration{1250 * time.Millisecond, 3500 * time.Millisecond}; !slices.Equal(at, want) {
			t.Errorf("reports at %v, want %v", at, want)
		}
	})
}
