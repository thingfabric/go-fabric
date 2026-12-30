// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package subscription

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSessionSubscriptionsChangedHook: the hook fires with the session id
// when a subscription is added on it and when one is closed on it, until it is
// stopped (matter.js SessionManager subscriptionsChanged,
// SessionManager.ts:323-333 at 2fc8945be; observed in
// SessionsBehavior's #subscriptionsChanged, SessionsBehavior.ts:76-95), and says
// nothing for the session's own close: matter.js stays silent for a session that is closing
// (session.isClosing, SessionManager.ts:325-327).
func TestSessionSubscriptionsChangedHook(t *testing.T) {
	t.Parallel()
	m := newTestManager(Config{Version: versiontest.Profile()})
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
	m := newTestManager(Config{Version: versiontest.Profile(), MaxIntervalCeilingSeconds: 60})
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
// 2fc8945be), and a closing session's changes are silent (`isClosing`,
// SessionManager.ts:325-327; the `subscriptionsChanged` observers go, :335-338).
// So is a subscription that begins and ends on the session meanwhile, and one
// that leaves it for a newer session, which is told of what it took over and
// of its end.
func TestSessionSubscriptionsChangedSilentFromTheFarewell(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		flush  func(m *Manager)
		during func(t *testing.T, m *Manager)
		want   []uint16
	}{
		"session":               {flush: flushSession5},
		"fabric":                {flush: flushFabric1},
		"a newer session takes": {flush: flushSession5, during: func(_ *testing.T, m *Manager) { m.MoveSession(5, 6) }, want: []uint16{6, 6}},
		"begun meanwhile": {flush: flushSession5, during: func(t *testing.T, m *Manager) {
			t.Helper()
			if err := m.Close(subscribeOn(t, m, 5, false).ID); err != nil {
				t.Error(err)
			}
		}},
		"begun meanwhile on the fabric": {flush: flushFabric1, during: func(t *testing.T, m *Manager) {
			t.Helper()
			if err := m.Close(subscribeOn(t, m, 7, false).ID); err != nil {
				t.Error(err)
			}
		}},
		"another session": {flush: flushSession5, during: func(t *testing.T, m *Manager) {
			t.Helper()
			subscribeOn(t, m, 7, false)
		}, want: []uint16{7}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newTestManager(Config{Version: versiontest.Profile()})
			sub := subscribeOn(t, m, 5, false)
			sub.EndPriming(time.Now())
			m.SetReportSender(func(_ context.Context, sub *Subscription, _ Report) {
				if tc.during != nil {
					tc.during(t, m)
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

func flushSession5(m *Manager) { m.FlushSession(context.Background(), 5) }

func flushFabric1(m *Manager) { m.FlushFabric(context.Background(), 1, 0) }

// TestSessionSubscriptionsChangedToldAfterTheFlush: the silence is the
// flush's. A session that stays although it was flushed — the store refused
// to remove its fabric — is told of its next subscription's end.
func TestSessionSubscriptionsChangedToldAfterTheFlush(t *testing.T) {
	t.Parallel()
	for name, flush := range map[string]func(*Manager){"session": flushSession5, "fabric": flushFabric1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newTestManager(Config{Version: versiontest.Profile()})
			sub := subscribeOn(t, m, 5, false)
			var seen []uint16
			m.OnSessionSubscriptionsChanged(func(id datatype.SessionID) { seen = append(seen, uint16(id)) })
			flush(m)
			if err := m.Close(sub.ID); err != nil {
				t.Fatal(err)
			}
			if want := []uint16{5}; !slices.Equal(seen, want) {
				t.Errorf("hook saw %v, want %v", seen, want)
			}
		})
	}
}

// TestSessionSubscriptionsChangedAfterAMoveBesideTheFlush: a subscription that
// moves to a newer session while the older one is flushed ends told, however
// the two interleave.
func TestSessionSubscriptionsChangedAfterAMoveBesideTheFlush(t *testing.T) {
	t.Parallel()
	for range 500 {
		m := newTestManager(Config{Version: versiontest.Profile()})
		sub := subscribeOn(t, m, 5, false)
		var wg sync.WaitGroup
		wg.Go(func() { flushSession5(m) })
		wg.Go(func() { m.MoveSession(5, 6) })
		wg.Wait()
		var seen []uint16
		m.OnSessionSubscriptionsChanged(func(id datatype.SessionID) { seen = append(seen, uint16(id)) })
		if err := m.Close(sub.ID); err != nil {
			t.Fatal(err)
		}
		if want := []uint16{6}; !slices.Equal(seen, want) {
			t.Fatalf("hook saw %v, want %v", seen, want)
		}
	}
}
