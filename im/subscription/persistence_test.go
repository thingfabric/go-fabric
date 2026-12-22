// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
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
	m := newTestManager(Config{MaxIntervalCeilingSeconds: 60})
	p := samplePeerSubscription()
	p.SendInterval = 97 * time.Second
	sub, err := m.Restore(p, 0x4242)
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
	m := newTestManager(Config{MaxSubscriptionsPerFabric: 1})
	p := samplePeerSubscription()
	if _, err := m.Restore(p, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Restore(p, 2); !errors.Is(err, ErrIDInUse) {
		t.Fatalf("duplicate id: err = %v, want ErrIDInUse", err)
	}
	q := p
	q.SubscriptionID++
	if _, err := m.Restore(q, 2); !errors.Is(err, ErrFabricQuotaExceeded) {
		t.Fatalf("quota: err = %v, want ErrFabricQuotaExceeded", err)
	}
	z := p
	z.SubscriptionID = 0
	if _, err := m.Restore(z, 2); err == nil {
		t.Fatal("zero id must be refused")
	}
	inv := p
	inv.SubscriptionID = 77
	inv.FabricIndex = 9
	inv.MinIntervalFloor, inv.MaxInterval = 10, 5
	if _, err := m.Restore(inv, 2); !errors.Is(err, ErrCadenceOutOfRange) {
		t.Fatalf("inverted cadence: err = %v", err)
	}
}

// terminationRecorder counts the terminated hook per subscription id
// and records the fabric index each call carried.
type terminationRecorder struct {
	mu      sync.Mutex
	ids     []uint32
	fabrics []datatype.FabricIndex
}

func (r *terminationRecorder) record(id uint32, fabricIndex datatype.FabricIndex) {
	r.mu.Lock()
	r.ids = append(r.ids, id)
	r.fabrics = append(r.fabrics, fabricIndex)
	r.mu.Unlock()
}

func (r *terminationRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.ids)
}

// TestTerminatedHook_SeparatesTerminationFromClose pins which close paths
// end a subscription for good (matter.js `isTerminated`) and which only
// close it with its session.
func TestTerminatedHook_SeparatesTerminationFromClose(t *testing.T) {
	t.Parallel()
	ep := uint16(7)
	cases := []struct {
		name       string
		close      func(m *Manager, sub *Subscription)
		terminated bool
	}{
		{"Close", func(m *Manager, s *Subscription) { _ = m.Close(s.ID) }, true},
		{"Release", func(m *Manager, s *Subscription) { _ = m.Release(s.ID) }, false},
		{"ClosePeer", func(m *Manager, s *Subscription) { m.ClosePeer(s.FabricIndex, s.PeerNodeID) }, true},
		{"CloseFabric", func(m *Manager, s *Subscription) { m.CloseFabric(s.FabricIndex) }, true},
		{"CloseSession", func(m *Manager, s *Subscription) { m.CloseSession(s.CurrentSessionID()) }, false},
		{"CloseFabricExcept", func(m *Manager, s *Subscription) { m.CloseFabricExcept(s.FabricIndex, 0) }, false},
		{"ReplaceSessionDuplicate", func(m *Manager, s *Subscription) {
			if _, err := m.Subscribe(SubscribeArgs{
				FabricIndex: s.FabricIndex, PeerNodeID: s.PeerNodeID, SessionID: s.CurrentSessionID(),
				MinIntervalFloor: 1, MaxIntervalCeiling: 10,
				AttributePaths: []im.ConcreteAttributePath{{}}, ReplaceSessionDuplicate: true,
			}); err != nil {
				t.Error(err)
			}
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newTestManager(Config{})
			var rec terminationRecorder
			closed := 0
			m.SetOnSubscriptionTerminated(rec.record)
			m.SetOnSubscriptionClosed(func(uint32) { closed++ })
			sub, err := m.Subscribe(SubscribeArgs{
				FabricIndex: 1, PeerNodeID: 0xC0, SessionID: 5, MinIntervalFloor: 1, MaxIntervalCeiling: 10,
				AttributePaths: []im.ConcreteAttributePath{{HasEndpoint: true, Endpoint: datatype.EndpointNumber(ep)}},
			})
			if err != nil {
				t.Fatal(err)
			}
			tc.close(m, sub)
			if closed == 0 {
				t.Fatal("the close hook must fire on every close path")
			}
			want := 0
			if tc.terminated {
				want = 1
			}
			if got := rec.count(); got != want {
				t.Fatalf("terminated hook fired %d times, want %d", got, want)
			}
			rec.mu.Lock()
			defer rec.mu.Unlock()
			for _, f := range rec.fabrics {
				if f != 1 {
					t.Errorf("terminated hook carried fabric %d, want the subscription's fabric 1", f)
				}
			}
		})
	}
}

// TestPeerSubscription_KeepsWildcardPathFlags: a wildcard path's
// WildcardPathFlags survive the persisted round trip and reach the
// restored subscription, so a re-established subscription skips what the
// controller asked it to skip; its WildcardFilterConfigurationVersion is
// not kept, as the matter.js record keeps none (review II,
// R2-P6-store-0501).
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
	m := newTestManager(Config{MaxIntervalCeilingSeconds: 60})
	sub, err := m.Restore(out, 0x4242)
	if err != nil {
		t.Fatal(err)
	}
	if got := sub.AttributePaths[0].WildcardPathFlags; got != want.WildcardPathFlags {
		t.Fatalf("restored flags = %#x, want %#x", got, want.WildcardPathFlags)
	}
}

// TestRestore_BoundsThePersistedSendInterval: a persisted send interval
// is held to the bounds a derived one keeps — at most maxSendInterval, at
// least the floor and the granted minimum (review II, R2-P6-store-0518).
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
		m := newTestManager(Config{MaxIntervalCeilingSeconds: 60})
		p := samplePeerSubscription()
		p.SendInterval, p.MinIntervalFloor = tc.send, tc.floor
		sub, err := m.Restore(p, 0x4242)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := sub.SendInterval(); got != tc.want {
			t.Errorf("%s: send interval = %s, want %s", tc.name, got, tc.want)
		}
	}
}
