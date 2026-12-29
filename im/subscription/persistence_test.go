// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package subscription

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func samplePeerSubscription() PeerSubscription {
	return PeerSubscription{
		SubscriptionID: 0xA1B2C3D4,
		FabricIndex:    2,
		PeerNodeID:     0x1122334455667788,
		AttributeRequests: []im.ConcreteAttributePath{
			{HasEndpoint: true, Endpoint: 3, HasCluster: true, Cluster: 0x6, HasAttribute: true, Attribute: 0},
			{}, // full wildcard
			{HasNode: true, Node: 9, HasCluster: true, Cluster: 0x1D, HasListIndex: true, ListIndex: 4},
		},
		EventRequests: []im.ConcreteEventPath{
			{HasEndpoint: true, Endpoint: 0, HasCluster: true, Cluster: 0x28, HasEvent: true, Event: 1, IsUrgent: true},
			{},
		},
		IsFabricFiltered:   true,
		MinIntervalFloor:   2,
		MaxIntervalCeiling: 600,
		MaxInterval:        600,
		SendInterval:       300 * time.Second,
	}
}

func TestPeerSubscription_JSONRoundTrip(t *testing.T) {
	t.Parallel()
	in := samplePeerSubscription()
	b, err := MarshalPeerSubscription(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := UnmarshalPeerSubscription(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip lost data:\n in  %+v\n out %+v", in, out)
	}
}

func TestUnmarshalPeerSubscription_RejectsUnknownVersionAndBadIntervals(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"version":  `{"v":99,"subscriptionId":1}`,
		"negative": `{"v":1,"subscriptionId":1,"minIntervalFloor":-1}`,
		"overflow": `{"v":1,"subscriptionId":1,"maxInterval":99999999999}`,
		"garbage":  `not json`,
	} {
		if _, err := UnmarshalPeerSubscription([]byte(raw)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// TestRestore_KeepsIDAndNegotiatedIntervals: a restored subscription runs
// under its old id with the stored max and send intervals, not freshly
// negotiated ones (matter.js useAsMaxInterval / useAsSendInterval).
func TestRestore_KeepsIDAndNegotiatedIntervals(t *testing.T) {
	t.Parallel()
	m := newTestManager(Config{Version: versiontest.Profile(), MaxIntervalCeilingSeconds: 60})
	p := samplePeerSubscription()
	p.SendInterval = 97 * time.Second
	sub, err := m.Restore(p, 0x4242, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sub.ID != p.SubscriptionID || sub.CurrentSessionID() != 0x4242 {
		t.Fatalf("restored id/session = %#x/%#x", sub.ID, sub.CurrentSessionID())
	}
	if sub.MaxIntervalCeiling != 600 {
		t.Fatalf("max interval re-negotiated to %d, want the stored 600 (no clamp on restore)", sub.MaxIntervalCeiling)
	}
	if got := sub.SendInterval(); got != 97*time.Second {
		t.Fatalf("send interval = %s, want the stored 97s", got)
	}
	if got, err := m.Get(p.SubscriptionID); err != nil || got != sub {
		t.Fatal("restored subscription not addressable by its old id")
	}
	if back := sub.PeerSubscription(true); back.SendInterval != 97*time.Second || back.SubscriptionID != p.SubscriptionID {
		t.Fatalf("re-captured record = %+v", back)
	}
	// The allocator must never hand out the restored id again.
	for range 100 {
		fresh, err := m.Subscribe(SubscribeArgs{FabricIndex: 3, MinIntervalFloor: 1, MaxIntervalCeiling: 10, AttributePaths: []im.ConcreteAttributePath{{}}, KeepSubscriptions: true})
		if err != nil {
			t.Fatal(err)
		}
		if fresh.ID == p.SubscriptionID {
			t.Fatal("allocator reused a restored id")
		}
		_ = m.Release(fresh.ID)
	}
}

func TestRestore_Refusals(t *testing.T) {
	t.Parallel()
	m := newTestManager(Config{Version: versiontest.Profile(), MaxSubscriptionsPerFabric: 1})
	p := samplePeerSubscription()
	if _, err := m.Restore(p, 1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Restore(p, 2, nil); !errors.Is(err, ErrIDInUse) {
		t.Fatalf("duplicate id: err = %v, want ErrIDInUse", err)
	}
	q := p
	q.SubscriptionID++
	if _, err := m.Restore(q, 2, nil); !errors.Is(err, ErrFabricQuotaExceeded) {
		t.Fatalf("quota: err = %v, want ErrFabricQuotaExceeded", err)
	}
	z := p
	z.SubscriptionID = 0
	if _, err := m.Restore(z, 2, nil); err == nil {
		t.Fatal("zero id must be refused")
	}
	inv := p
	inv.SubscriptionID = 77
	inv.FabricIndex = 9
	inv.MinIntervalFloor, inv.MaxInterval = 10, 5
	if _, err := m.Restore(inv, 2, nil); !errors.Is(err, ErrCadenceOutOfRange) {
		t.Fatalf("inverted cadence: err = %v", err)
	}
}

// TestEndedSeparatesTerminationFromClose pins that every close path tells the
// subscription's state of its end once, after the subscription closed and left
// the manager, and how: matter.js terminates with close and not with
// closeForShutdown (packages/node/src/node/server/ServerSubscription.ts:788-794 at 2fc8945be).
func TestEndedSeparatesTerminationFromClose(t *testing.T) {
	t.Parallel()
	ep := uint16(7)
	cases := []struct {
		name  string
		close func(m *Manager, sub *Subscription)
		want  End
	}{
		{"Close", func(m *Manager, s *Subscription) { _ = m.Close(s.ID) }, EndForGood},
		{"Release", func(m *Manager, s *Subscription) { _ = m.Release(s.ID) }, EndReleased},
		{"ClosePeer", func(m *Manager, s *Subscription) { m.ClosePeer(s.FabricIndex, s.PeerNodeID) }, EndForGood},
		{"CloseFabric", func(m *Manager, s *Subscription) { m.CloseFabric(s.FabricIndex) }, EndForGood},
		{"CloseSession", func(m *Manager, s *Subscription) { m.CloseSession(s.CurrentSessionID()) }, EndWithSession},
		{"CloseWithSession", func(m *Manager, s *Subscription) { _ = m.CloseWithSession(s.ID) }, EndWithSession},
		{"CloseFabricExcept", func(m *Manager, s *Subscription) { m.CloseFabricExcept(s.FabricIndex, 0) }, EndWithSession},
		{"CloseSession at the shutdown", func(m *Manager, s *Subscription) { m.BeginShutdown(); m.CloseSession(s.CurrentSessionID()) }, EndAtShutdown},
		{"CloseWithSession at the shutdown", func(m *Manager, s *Subscription) { m.BeginShutdown(); _ = m.CloseWithSession(s.ID) }, EndAtShutdown},
		{"Close at the shutdown", func(m *Manager, s *Subscription) { m.BeginShutdown(); _ = m.Close(s.ID) }, EndForGood},
		{"ReplaceSessionDuplicate", func(m *Manager, s *Subscription) {
			if _, err := m.Subscribe(SubscribeArgs{
				FabricIndex: s.FabricIndex, PeerNodeID: s.PeerNodeID, SessionID: s.CurrentSessionID(),
				MinIntervalFloor: 1, MaxIntervalCeiling: 10,
				AttributePaths: []im.ConcreteAttributePath{{}}, ReplaceSessionDuplicate: true,
			}); err != nil {
				t.Error(err)
			}
		}, EndForGood},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newTestManager(Config{Version: versiontest.Profile()})
			var ends []End
			state := EndFunc(func(sub *Subscription, end End) {
				ends = append(ends, end)
				if _, err := m.Get(sub.ID); err == nil || !sub.IsClosed() {
					t.Errorf("told while the manager holds the subscription (%v) or it is open", err)
				}
			})
			sub, err := m.Subscribe(SubscribeArgs{
				FabricIndex: 1, PeerNodeID: 0xC0, SessionID: 5, MinIntervalFloor: 1, MaxIntervalCeiling: 10,
				AttributePaths: []im.ConcreteAttributePath{{HasEndpoint: true, Endpoint: datatype.EndpointNumber(ep)}},
				State:          state,
			})
			if err != nil {
				t.Fatal(err)
			}
			tc.close(m, sub)
			_ = m.Close(sub.ID) // ended already
			if !slices.Equal(ends, []End{tc.want}) {
				t.Fatalf("told %v, want one end, %v", ends, tc.want)
			}
		})
	}
}

// TestPeerSubscription_KeepsWildcardPathFlags: a wildcard path's
// WildcardPathFlags survive the persisted round trip and reach the
// restored subscription, so a re-established subscription skips what the
// controller asked it to skip; its WildcardFilterConfigurationVersion is
// not kept, as the matter.js record keeps none.
func TestPeerSubscription_KeepsWildcardPathFlags(t *testing.T) {
	t.Parallel()
	in := samplePeerSubscription()
	in.AttributeRequests = []im.ConcreteAttributePath{
		{WildcardPathFlags: im.WildcardSkipRootNode | im.WildcardSkipDiagnosticsClusters, WildcardFilterConfigurationVersion: 3, HasWildcardFilterConfigurationVersion: true},
		{HasEndpoint: true, Endpoint: 1},
	}
	b, err := MarshalPeerSubscription(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := UnmarshalPeerSubscription(b)
	if err != nil {
		t.Fatal(err)
	}
	want := im.ConcreteAttributePath{WildcardPathFlags: im.WildcardSkipRootNode | im.WildcardSkipDiagnosticsClusters}
	if got := out.AttributeRequests[0]; got != want {
		t.Fatalf("persisted flagged path = %+v, want %+v", got, want)
	}
	if got := out.AttributeRequests[1]; got != in.AttributeRequests[1] {
		t.Fatalf("unflagged path = %+v, want %+v", got, in.AttributeRequests[1])
	}
	m := newTestManager(Config{Version: versiontest.Profile(), MaxIntervalCeilingSeconds: 60})
	sub, err := m.Restore(out, 0x4242, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := sub.AttributePaths[0].WildcardPathFlags; got != want.WildcardPathFlags {
		t.Fatalf("restored flags = %#x, want %#x", got, want.WildcardPathFlags)
	}
}

// TestRestore_BoundsThePersistedSendInterval: a persisted send interval
// is held to the bounds a derived one keeps — at most maxSendInterval, at
// least the floor and the granted minimum.
func TestRestore_BoundsThePersistedSendInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		send  time.Duration
		floor uint16
		want  time.Duration
	}{
		{"above the cap", 10 * time.Hour, 2, maxSendInterval},
		{"below the granted minimum", time.Millisecond, 0, minGrantedIntervalSeconds * time.Second},
		{"below the floor", 3 * time.Second, 30, 30 * time.Second},
		{"inside", 90 * time.Second, 2, 90 * time.Second},
	} {
		m := newTestManager(Config{Version: versiontest.Profile(), MaxIntervalCeilingSeconds: 60})
		p := samplePeerSubscription()
		p.SendInterval, p.MinIntervalFloor = tc.send, tc.floor
		sub, err := m.Restore(p, 0x4242, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := sub.SendInterval(); got != tc.want {
			t.Errorf("%s: send interval = %s, want %s", tc.name, got, tc.want)
		}
	}
}
