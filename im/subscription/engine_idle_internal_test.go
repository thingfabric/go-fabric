// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/im"
)

// TestEngineIdlesWithoutSubscriptions: the engine holds no timer while there
// is no subscription, ticks from the admission of one, and rests again once
// the last has closed.
func TestEngineIdlesWithoutSubscriptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Unix(1_700_000_000, 0))
		reports := 0
		m := NewManager(Config{Clock: clk, TickInterval: time.Second}, nil)
		m.SetReportSender(func(context.Context, *Subscription, Report) ReportOutcome {
			reports++
			return Sent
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
			clk.Advance(time.Second)
			armed("closed", 0)
		}
		m.Stop()
		if _, err := m.Subscribe(SubscribeArgs{FabricIndex: 1, SessionID: 1, MaxIntervalCeiling: 60}); err == nil {
			armed("subscribed after the stop", 0)
		}
	})
}
