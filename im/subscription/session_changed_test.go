// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package subscription

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestSessionSubscriptionsChangedHook: the hook fires with the session id
// when a subscription is added on it and when one is closed on it, until it is
// stopped (matter.js SessionManager subscriptionsChanged,
// SessionManager.ts:315-325 at effbe2151; observed in
// SessionsBehavior's #subscriptionsChanged, SessionsBehavior.ts:76-95), and says
// nothing for the session's own close: matter.js stays silent for a session that is closing
// (session.isClosing, SessionManager.ts:317-319).
func TestSessionSubscriptionsChangedHook(t *testing.T) {
	t.Parallel()
	m := newTestManager(Config{})
	var seen []uint16
	stop := m.OnSessionSubscriptionsChanged(func(id datatype.SessionID) { seen = append(seen, uint16(id)) })
	subscribe := func() *Subscription {
		t.Helper()
		sub, err := m.Subscribe(SubscribeArgs{
			FabricIndex: 1, PeerNodeID: 0xC0, SessionID: 5, MinIntervalFloor: 1, MaxIntervalCeiling: 10,
			AttributePaths: []im.ConcreteAttributePath{{}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}
	first, second := subscribe(), subscribe()
	if err := m.Close(first.ID); err != nil {
		t.Fatal(err)
	}
	if want := []uint16{5, 5, 5}; !slices.Equal(seen, want) {
		t.Fatalf("hook saw %v, want %v (two added, one closed)", seen, want)
	}
	m.CloseSession(second.CurrentSessionID())
	if !second.IsClosed() || len(seen) != 3 {
		t.Fatalf("hook saw %v after the session closed (subscription closed: %v), want nothing more", seen, second.IsClosed())
	}
	stop()
	if _, err := m.Subscribe(SubscribeArgs{
		FabricIndex: 1, PeerNodeID: 0xC0, SessionID: 6, MinIntervalFloor: 1, MaxIntervalCeiling: 10,
		AttributePaths: []im.ConcreteAttributePath{{}},
	}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 3 {
		t.Errorf("a detached hook fired: %v", seen)
	}
}

// TestSessionSubscriptionsChangedHookOnRestore: a former subscription
// restored on a session after a restart is a subscription added on it —
// the hook fires for it as for one Subscribe admits.
func TestSessionSubscriptionsChangedHookOnRestore(t *testing.T) {
	t.Parallel()
	m := newTestManager(Config{MaxIntervalCeilingSeconds: 60})
	var seen []uint16
	m.OnSessionSubscriptionsChanged(func(id datatype.SessionID) { seen = append(seen, uint16(id)) })
	if _, err := m.Restore(samplePeerSubscription(), 0x4242, nil); err != nil {
		t.Fatal(err)
	}
	if want := []uint16{0x4242}; !slices.Equal(seen, want) {
		t.Fatalf("hook saw %v after Restore, want %v", seen, want)
	}
}

// TestSessionSubscriptionsChangedSilentFromTheFarewell: a subscription that a
// failed report of its session's farewell flush ends is not told either.
// matter.js marks the session closing before the flush (`#closing.emit`,
// packages/protocol/src/session/Session.ts:311, before `shutdownLogic`, :313, at
// effbe2151), and a closing session's changes are silent (`isClosing`,
// SessionManager.ts:317-319; the `subscriptionsChanged` observers go, :327-330). One that a newer session took over before it ended is told on that
// one.
func TestSessionSubscriptionsChangedSilentFromTheFarewell(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		flush func(m *Manager)
		moves bool
		want  []uint16
	}{
		"session":               {func(m *Manager) { m.FlushSession(t.Context(), 5) }, false, nil},
		"fabric":                {func(m *Manager) { m.FlushFabric(t.Context(), 1, 0) }, false, nil},
		"a newer session takes": {func(m *Manager) { m.FlushSession(t.Context(), 5) }, true, []uint16{5, 6, 6}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newTestManager(Config{})
			sub, err := m.Subscribe(SubscribeArgs{
				FabricIndex: 1, PeerNodeID: 0xC0, SessionID: 5, MinIntervalFloor: 1, MaxIntervalCeiling: 10,
				AttributePaths: []im.ConcreteAttributePath{{}},
			})
			if err != nil {
				t.Fatal(err)
			}
			sub.EndPriming(time.Now())
			m.SetReportSender(func(_ context.Context, sub *Subscription, _ Report) {
				if tc.moves {
					m.MoveSession(5, 6)
				}
				if err := m.Release(sub.ID); err != nil {
					t.Error(err)
				}
			})
			var seen []uint16
			m.OnSessionSubscriptionsChanged(func(id datatype.SessionID) { seen = append(seen, uint16(id)) })
			m.OnAttributeChanged(im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, Cluster: 6, HasAttribute: true})
			tc.flush(m)
			if !sub.IsClosed() || !slices.Equal(seen, tc.want) {
				t.Errorf("hook saw %v (subscription closed: %v), want %v", seen, sub.IsClosed(), tc.want)
			}
		})
	}
}
