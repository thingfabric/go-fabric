// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription

import (
	"maps"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestPerFabricCountsTheTable: whichever way subscriptions leave the manager,
// the count of each fabric is the number of its entries, and a fabric without
// one has no count. A close by peer leaves the one still priming.
func TestPerFabricCountsTheTable(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		leave func(t *testing.T, m *Manager, first *Subscription)
		want  map[datatype.FabricIndex]int
	}{
		"nothing": {func(*testing.T, *Manager, *Subscription) {}, map[datatype.FabricIndex]int{1: 4, 2: 1}},
		"Close": {func(t *testing.T, m *Manager, first *Subscription) {
			t.Helper()
			if err := m.Close(first.ID); err != nil {
				t.Error(err)
			}
		}, map[datatype.FabricIndex]int{1: 3, 2: 1}},
		"Release, twice": {func(_ *testing.T, m *Manager, first *Subscription) {
			_ = m.Release(first.ID)
			_ = m.Release(first.ID)
		}, map[datatype.FabricIndex]int{1: 3, 2: 1}},
		"CloseSession":             {func(_ *testing.T, m *Manager, _ *Subscription) { m.CloseSession(0x10) }, map[datatype.FabricIndex]int{1: 1, 2: 1}},
		"closeSessionEstablished":  {func(_ *testing.T, m *Manager, _ *Subscription) { m.closeSessionEstablished(0x10) }, map[datatype.FabricIndex]int{1: 2, 2: 1}},
		"ClosePeer":                {func(_ *testing.T, m *Manager, _ *Subscription) { m.ClosePeer(1, 0xA1) }, map[datatype.FabricIndex]int{1: 2, 2: 1}},
		"CloseFabric":              {func(_ *testing.T, m *Manager, _ *Subscription) { m.CloseFabric(1) }, map[datatype.FabricIndex]int{2: 1}},
		"CloseFabricExcept":        {func(_ *testing.T, m *Manager, _ *Subscription) { m.CloseFabricExcept(1, 0x11) }, map[datatype.FabricIndex]int{1: 1, 2: 1}},
		"CloseFabricExcept nobody": {func(_ *testing.T, m *Manager, _ *Subscription) { m.CloseFabricExcept(1, 0) }, map[datatype.FabricIndex]int{2: 1}},
		"evicted": {func(_ *testing.T, m *Manager, _ *Subscription) {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.evictOldestLocked(2)
		}, map[datatype.FabricIndex]int{1: 4}},
	} {
		m := newTestManager(Config{MaxSubscriptionsPerFabric: 8})
		add := func(f datatype.FabricIndex, peer datatype.NodeID, session datatype.SessionID, priming bool) *Subscription {
			sub, err := m.Subscribe(SubscribeArgs{FabricIndex: f, PeerNodeID: peer, SessionID: session, MaxIntervalCeiling: 60, KeepSubscriptions: true, Priming: priming, AttributePaths: []im.ConcreteAttributePath{{}}})
			if err != nil {
				t.Fatal(err)
			}
			return sub
		}
		first := add(1, 0xA1, 0x10, false)
		add(1, 0xA1, 0x10, false)
		add(1, 0xA1, 0x10, true)
		add(1, 0xB2, 0x11, false)
		add(2, 0xA1, 0x20, false)
		tc.leave(t, m, first)
		counted := map[datatype.FabricIndex]int{}
		for _, sub := range m.byID {
			counted[sub.FabricIndex]++
		}
		if !maps.Equal(m.perFabric, tc.want) || !maps.Equal(counted, tc.want) {
			t.Errorf("%s: counts %v, entries %v; want %v (fabrics %v)", name, m.perFabric, counted, tc.want, slices.Sorted(maps.Keys(counted)))
		}
	}
}
