// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"log/slog"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/surface"
)

// TestReachRecorderEndsASubscriptionAtItsOneSignal: the bridge tells the end of
// a subscription once. The record ends it there with the reason told before,
// with the fabric's teardown, with this node's limit for one terminated for no
// other reason, or with its session's close; only an end the subscriber can come
// back from arms the offline check.
func TestReachRecorderEndsASubscriptionAtItsOneSignal(t *testing.T) {
	t.Parallel()
	const id = uint32(7)
	for _, c := range []struct {
		name, reason string
		before       []pairsignal.Event
		cause        string
		failures     int
		offline      bool
	}{
		{name: "the session closed", reason: diagreport.EndSessionClosed, offline: true},
		{name: "terminated for no reason told", reason: diagreport.EndSubscriptionLimit, cause: "terminated"},
		{
			name: "unacknowledged", reason: diagreport.EndReportUnacknowledged, cause: "terminated", failures: 3, offline: true,
			before: []pairsignal.Event{{Kind: pairsignal.SubscriptionEnding, SubscriptionID: id, Cause: diagreport.EndReportUnacknowledged, Count: 3}},
		},
		{
			name: "refused", reason: diagreport.EndPeerRefused, cause: "terminated",
			before: []pairsignal.Event{{Kind: pairsignal.SubscriptionEnding, SubscriptionID: id, Cause: diagreport.EndPeerRefused}},
		},
		{
			name: "the fabric removed", reason: diagreport.EndFabricRemoved, cause: "terminated",
			before: []pairsignal.Event{{Kind: pairsignal.FabricClosing, FabricIndex: 1, Cause: "removed"}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
			rec := newReachRecorder(&Node{cfg: Config{Surface: surface.Policies{Version: surface.Matter16}, Clock: clk}, logger: slog.New(slog.DiscardHandler)}, nil)
			rec.signal(pairsignal.Event{Kind: pairsignal.SubscriptionEstablished, SubscriptionID: id, FabricIndex: 1, SessionID: 9, MaxInterval: 60})
			for _, e := range c.before {
				rec.signal(e)
			}
			rec.signal(pairsignal.Event{Kind: pairsignal.SubscriptionClosed, SubscriptionID: id, Cause: c.cause})
			f := rec.fabrics[1]
			if len(rec.subs) != 0 || len(f.ended) != 1 {
				t.Fatalf("%d subscriptions live, %d ended; want the one ended", len(rec.subs), len(f.ended))
			}
			if got := f.ended[0]; got.EndReason != c.reason || got.Failures != c.failures || !got.Ended.Equal(clk.Now()) {
				t.Errorf("ended %+v, want reason %q and %d failures", got, c.reason, c.failures)
			}
			if ev := f.events.lastOf(diagreport.ReachSubscriptionEnded, id); ev == nil || ev.Reason != c.reason {
				t.Errorf("event %+v, want reason %q", ev, c.reason)
			}
			if armed := len(clk.Armed()) != 0; armed != c.offline {
				t.Errorf("offline check armed %v, want %v", armed, c.offline)
			}
		})
	}
}
