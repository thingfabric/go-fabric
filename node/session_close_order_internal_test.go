// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// closeOrderMetrics records the bridge's step of a session close: the
// sessions.open gauge Bridge.SessionClosed sets, once armed.
type closeOrderMetrics struct {
	armed  atomic.Bool
	record func(string)
}

func (*closeOrderMetrics) Counter(context.Context, string, int64) {}

func (m *closeOrderMetrics) Gauge(_ context.Context, name string, _ int64) {
	if name == MetricSessionsOpen && m.armed.Load() {
		m.record("bridge")
	}
}

// TestSessionCloseRunsSubscriptionsThenBridgeThenEvents pins the order of
// the three close observers the node registers on its session table
// (node/security.go, C3 L3): the session's subscriptions fall first, then
// the bridge forgets the session (Bridge.SessionClosed, which
// AttachSessionRegistry registers, sets the sessions.open gauge), then the
// node reports the close to its observers.
func TestSessionCloseRunsSubscriptionsThenBridgeThenEvents(t *testing.T) {
	t.Parallel()
	var got sessionEventCounts
	metrics := &closeOrderMetrics{record: got.add}
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSOff{}
	cfg.Metrics = metrics
	n := newMDNSTestNode(t, cfg)
	entry, err := openSigmaFresh(n.sec.sessions, 1, 2, 3, sigma.SessionKeys{})
	if err != nil {
		t.Fatal(err)
	}
	id := entry.SessionID()
	n.sessionEvents.opened(id)
	if _, err := n.sec.subs.Subscribe(subscription.SubscribeArgs{
		FabricIndex: 1, PeerNodeID: 2, SessionID: id, MaxIntervalCeiling: 60,
	}); err != nil {
		t.Fatal(err)
	}
	closing := atomic.Bool{}
	n.Observe(Observers{
		OnSubscriptionsChanged: func(context.Context, SessionInfo) {
			if closing.Load() {
				got.add("subscriptions")
			}
		},
		OnSessionClosed: func(context.Context, SessionInfo) { got.add("events") },
	})
	closing.Store(true)
	metrics.armed.Store(true)
	if err := n.sec.sessions.Close(id); err != nil {
		t.Fatal(err)
	}
	want := []string{"subscriptions", "bridge", "events"}
	if events := got.list(); len(events) != len(want) || events[0] != want[0] || events[1] != want[1] || events[2] != want[2] {
		t.Fatalf("close steps %v, want %v", events, want)
	}
}
