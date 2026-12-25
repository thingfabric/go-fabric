// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// closeOrderMetrics records the bridge's step of a session close: the
// sessions.open gauge Bridge.SessionClosed sets, once armed.
type closeOrderMetrics struct {
	armed  atomic.Bool
	record func(string)
	// closed reports whether the session's subscription is closed by then.
	closed func() bool
}

func (*closeOrderMetrics) Counter(context.Context, string, int64, ...slog.Attr) {}

func (m *closeOrderMetrics) Gauge(_ context.Context, name string, _ int64, _ ...slog.Attr) {
	if name == MetricSessionsOpen && m.armed.Load() {
		step := "bridge before the subscriptions"
		if m.closed() {
			step = "bridge after the subscriptions"
		}
		m.record(step)
	}
}

// TestSessionCloseRunsSubscriptionsThenBridgeThenEvents pins the order of
// the three close observers the node registers on its session table
// (node/security.go): the session's subscriptions fall first, without a
// report of their own, then
// the bridge forgets the session (Bridge.SessionClosed, which
// AttachSessionRegistry registers, sets the sessions.open gauge), then the
// node reports the close to its observers, with no subscription left on the
// session. matter.js reports the closed session after its subscriptions left it
// (closeSubscriptions(),
// packages/protocol/src/session/NodeSession.ts:498 at effbe2151, before
// registeredSessions.delete, :503) and
// counts them then (packages/node/src/behavior/system/sessions/
// SessionsBehavior.ts:67-74, #sessionClosed).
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
	sub, err := n.sec.subs.Subscribe(subscription.SubscribeArgs{
		FabricIndex: 1, PeerNodeID: 2, SessionID: id, MaxIntervalCeiling: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionDiagnosticsOf(n, id); got.Subscriptions != 1 {
		t.Fatalf("open session %+v, want one subscription", got)
	}
	// The gauge reports a set it reported before: closing another session
	// of the fabric first reports fabric 1's set at 1, so the armed close
	// below reports it at 0.
	other, err := openSigmaFresh(n.sec.sessions, 1, 2, 4, sigma.SessionKeys{})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.sec.sessions.Close(other.SessionID()); err != nil {
		t.Fatal(err)
	}
	closing := atomic.Bool{}
	var closed SessionInfo
	n.Observe(Observers{
		OnSubscriptionsChanged: func(context.Context, SessionInfo) {
			if closing.Load() {
				got.add("subscriptions")
			}
		},
		OnSessionClosed: func(_ context.Context, s SessionInfo) {
			closed = s
			got.add("events")
		},
	})
	metrics.closed = sub.IsClosed
	closing.Store(true)
	metrics.armed.Store(true)
	if err := n.sec.sessions.Close(id); err != nil {
		t.Fatal(err)
	}
	if events, want := got.list(), []string{"bridge after the subscriptions", "events"}; !slices.Equal(events, want) {
		t.Fatalf("close steps %v, want %v", events, want)
	}
	if closed.ID != id || closed.Subscriptions != 0 || len(closed.SubscriptionIDs) != 0 {
		t.Errorf("closed %+v, want session %d without a subscription", closed, id)
	}
	if got := sessionDiagnosticsOf(n, id); got.ID != 0 {
		t.Errorf("the closed session is still in the diagnostics: %+v", got)
	}
}

// sessionDiagnosticsOf is session id in the node's session diagnostics, zero
// for none.
func sessionDiagnosticsOf(n *Node, id datatype.SessionID) SessionInfo {
	sessions := n.SessionDiagnostics().Sessions
	for i := range sessions {
		if sessions[i].ID == id {
			return sessions[i]
		}
	}
	return SessionInfo{}
}
