// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package subscription_test

// The keep-alive follows the subscription's last report by a send interval,
// whatever that report carried
// (packages/node/src/node/server/ServerSubscription.ts:484-489 at effbe2151). A
// report with nothing left for the subscriber counts as well; the bridge's
// sender sends it empty (bridge/subscribe_filtered_events_keepalive_test.go).

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
)

// firstReports ticks the bench once a second up to until and returns the
// reports it was handed, in order.
func firstReports(b *eventReportBench, until time.Duration) []reportCall {
	var out []reportCall
	for at := time.Second; at <= until; at += time.Second {
		b.tick(at)
		out = append(out, b.taken()...)
	}
	return out
}

func TestKeepAliveFollowsTheLastReport(t *testing.T) {
	t.Parallel()
	press := mkEventPath(1, switchCluster, initialPress)
	// A 1 s floor and a 60 s ceiling: send interval 48 s.
	args := func(paths ...im.ConcreteEventPath) subscription.SubscribeArgs {
		a := eventArgs(false, paths...)
		a.MinIntervalFloor = 1
		return a
	}
	isKeepAlive := func(c reportCall) bool { return c.hook == "attribute" && len(c.paths) == 0 }

	t.Run("an urgent event that is sent is the report of its interval", func(t *testing.T) {
		t.Parallel()
		b := newEventReportBench(t, args(urgent(press)), true)
		n := b.emit(1, switchCluster, initialPress, im.EventPriorityInfo)
		got := firstReports(b, 50*time.Second)
		if len(got) != 2 || got[0].hook != "event" || !equalNumbers(got[0].events, uint64(n)) || got[0].at != time.Second ||
			!isKeepAlive(got[1]) || got[1].at != 49*time.Second {
			t.Fatalf("reports = %+v, want the event at 1s and the keep-alive a send interval after it, at 49s", got)
		}
	})

	t.Run("a non-urgent event that is sent is the send interval's report", func(t *testing.T) {
		t.Parallel()
		b := newEventReportBench(t, args(im.ConcreteEventPath{}), true)
		n := b.emit(1, switchCluster, initialPress, im.EventPriorityInfo)
		got := firstReports(b, 96*time.Second)
		if len(got) != 2 || got[0].hook != "event" || !equalNumbers(got[0].events, uint64(n)) || got[0].at != 48*time.Second ||
			!isKeepAlive(got[1]) || got[1].at != 96*time.Second {
			t.Fatalf("reports = %+v, want the event at 48s with no keep-alive beside it, and the keep-alive at 96s", got)
		}
	})

	t.Run("an attribute change is the report of its interval", func(t *testing.T) {
		t.Parallel()
		a := eventArgs(true, press)
		a.MinIntervalFloor = 1
		b := newEventReportBench(t, a, true)
		b.m.OnAttributeChanged(mkPath(1, 0x0006, 0x0000))
		got := firstReports(b, 50*time.Second)
		if len(got) != 2 || got[0].hook != "attribute" || len(got[0].paths) != 1 || got[0].at != time.Second ||
			!isKeepAlive(got[1]) || got[1].at != 49*time.Second {
			t.Fatalf("reports = %+v, want the change at 1s and the keep-alive a send interval after it, at 49s", got)
		}
	})

	t.Run("an idle subscription's keep-alive leaves every send interval", func(t *testing.T) {
		t.Parallel()
		b := newEventReportBench(t, args(press), true)
		got := firstReports(b, 100*time.Second)
		if len(got) != 2 || !isKeepAlive(got[0]) || got[0].at != 48*time.Second || !isKeepAlive(got[1]) || got[1].at != 96*time.Second {
			t.Fatalf("reports = %+v, want keep-alives at 48s and 96s", got)
		}
	})
}
