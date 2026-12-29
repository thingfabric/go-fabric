// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/metriclabel"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/operational"
)

// recordingMetrics is a contract.Metrics that keeps what it was told: the
// counters summed over their attribute sets, the gauges per set, and
// every call whose keys are not its name's (contract.MetricAttributeKeys).
type recordingMetrics struct {
	mu       sync.Mutex
	counters map[string]int64
	gauges   map[string]map[string]int64
	bad      []error
}

func (r *recordingMetrics) check(name string, attrs []slog.Attr) {
	if err := metriclabel.Check(name, attrs); err != nil {
		r.bad = append(r.bad, err)
	}
}

func (r *recordingMetrics) Counter(_ context.Context, name string, delta int64, attrs ...slog.Attr) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.check(name, attrs)
	if r.counters == nil {
		r.counters = map[string]int64{}
	}
	r.counters[name] += delta
}

func (r *recordingMetrics) Gauge(_ context.Context, name string, value int64, attrs ...slog.Attr) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.check(name, attrs)
	if r.gauges == nil {
		r.gauges = map[string]map[string]int64{}
	}
	if r.gauges[name] == nil {
		r.gauges[name] = map[string]int64{}
	}
	r.gauges[name][metriclabel.Key(attrs)] = value
}

func (r *recordingMetrics) counter(name string) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counters[name]
}

// gauge returns the gauge name's level per attribute set, by canonical key.
func (r *recordingMetrics) gauge(name string) map[string]int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]int64{}
	for k, v := range r.gauges[name] {
		out[k] = v
	}
	return out
}

func (r *recordingMetrics) violations() []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]error(nil), r.bad...)
}

// TestMetricsPortAttach: without a port nothing is recorded and nothing
// panics; the panic hook counts; a detach stops the recording.
func TestMetricsPortAttach(t *testing.T) {
	t.Parallel()
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	b.panicRecovered()
	b.recordSessionsOpen(context.Background())
	b.recordSubscriptionsActive(context.Background(), nil)
	m := &recordingMetrics{}
	b.AttachMetrics(m)
	b.panicRecovered()
	if got := m.counter(contract.MetricPanicsRecovered); got != 1 {
		t.Errorf("panics.recovered = %d, want 1", got)
	}
	b.AttachMetrics(nil)
	b.panicRecovered()
	if got := m.counter(contract.MetricPanicsRecovered); got != 1 {
		t.Errorf("panics.recovered = %d after the detach, want 1", got)
	}
	var nilBridge *Bridge
	nilBridge.AttachMetrics(m)
	if bad := m.violations(); len(bad) != 0 {
		t.Errorf("calls off the key table: %v", bad)
	}
}

// sessionCounts is a SessionCounter answering what it holds.
type sessionCounts struct {
	mu sync.Mutex
	c  []operational.SessionCount
}

func (s *sessionCounts) SessionCounts() []operational.SessionCount {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]operational.SessionCount(nil), s.c...)
}

func (s *sessionCounts) set(c ...operational.SessionCount) {
	s.mu.Lock()
	s.c = c
	s.mu.Unlock()
}

// TestSessionsOpenGaugePerAttributeSet: sessions.open is one level per
// (fabric index, session type); a set that empties reads 0, also after a
// commissioning session moved onto its fabric, and every set reads 0
// once the bridge zeroes its gauges (Stop). No unlabelled total is
// reported.
func TestSessionsOpenGaugePerAttributeSet(t *testing.T) {
	t.Parallel()
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	m := &recordingMetrics{}
	b.AttachMetrics(m)
	reg := &sessionCounts{}
	b.obs.sessionCount.Store(&sessionCounterRef{c: reg})
	key := func(f datatype.FabricIndex, st metriclabel.SessionType) string {
		return metriclabel.Key(metriclabel.FabricSession(f, st))
	}
	want := func(step string, w map[string]int64) {
		t.Helper()
		got := m.gauge(contract.MetricSessionsOpen)
		if len(got) != len(w) {
			t.Errorf("%s: sets %v, want %v", step, got, w)
		}
		for k, v := range w {
			if got[k] != v {
				t.Errorf("%s: %s = %d, want %d (all %v)", step, k, got[k], v, got)
			}
		}
	}
	// A commissioning session before AddNOC: PASE on no fabric.
	reg.set(operational.SessionCount{PASE: true, Sessions: 1})
	b.recordSessionsOpen(context.Background())
	want("pase", map[string]int64{key(0, metriclabel.PASE): 1})
	// AddNOC adopts it onto fabric 1; two CASE sessions of fabric 2.
	reg.set(
		operational.SessionCount{PASE: true, FabricIndex: 1, Sessions: 1},
		operational.SessionCount{FabricIndex: 2, Sessions: 2},
	)
	b.recordSessionsOpen(context.Background())
	want("adopted", map[string]int64{
		key(0, metriclabel.PASE): 0, key(1, metriclabel.PASE): 1, key(2, metriclabel.CASE): 2,
	})
	// The commissioning session closes, fabric 1's CASE session opens.
	reg.set(
		operational.SessionCount{FabricIndex: 1, Sessions: 1},
		operational.SessionCount{FabricIndex: 2, Sessions: 2},
	)
	b.recordSessionsOpen(context.Background())
	want("closed", map[string]int64{
		key(0, metriclabel.PASE): 0, key(1, metriclabel.PASE): 0,
		key(1, metriclabel.CASE): 1, key(2, metriclabel.CASE): 2,
	})
	b.zeroGauges(context.Background())
	want("stop", map[string]int64{
		key(0, metriclabel.PASE): 0, key(1, metriclabel.PASE): 0,
		key(1, metriclabel.CASE): 0, key(2, metriclabel.CASE): 0,
	})
	if bad := m.violations(); len(bad) != 0 {
		t.Errorf("calls off the key table: %v", bad)
	}
}

// TestSubscriptionsActiveGaugePerFabric: subscriptions.active is one level
// per fabric; a fabric whose last subscription closes reads 0.
func TestSubscriptionsActiveGaugePerFabric(t *testing.T) {
	t.Parallel()
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	m := &recordingMetrics{}
	b.AttachMetrics(m)
	subs := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
	subs.SetReportSender(func(context.Context, *subscription.Subscription, subscription.Report) {})
	sub := func(f datatype.FabricIndex, sid datatype.SessionID) *subscription.Subscription {
		t.Helper()
		s, err := subs.Subscribe(subscription.SubscribeArgs{FabricIndex: f, PeerNodeID: 7, SessionID: sid, MaxIntervalCeiling: 60})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	key := func(f datatype.FabricIndex) string { return metriclabel.Key(metriclabel.Fabric(f)) }
	a := sub(1, 10)
	sub(2, 11)
	sub(2, 12)
	b.recordSubscriptionsActive(context.Background(), subs)
	if got := m.gauge(contract.MetricSubscriptionsActive); got[key(1)] != 1 || got[key(2)] != 2 || len(got) != 2 {
		t.Errorf("after three subscribes: %v", got)
	}
	if err := subs.Close(a.ID); err != nil {
		t.Fatal(err)
	}
	b.recordSubscriptionsActive(context.Background(), subs)
	if got := m.gauge(contract.MetricSubscriptionsActive); got[key(1)] != 0 || got[key(2)] != 2 || len(got) != 2 {
		t.Errorf("after fabric 1's close: %v", got)
	}
	if bad := m.violations(); len(bad) != 0 {
		t.Errorf("calls off the key table: %v", bad)
	}
}

// TestAttachMetricsSwapZeroesTheOldPort: a port swapped mid-run is left
// with every set at 0, the new one gets the current levels at once, and a
// detach zeroes the last port too.
func TestAttachMetricsSwapZeroesTheOldPort(t *testing.T) {
	t.Parallel()
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	reg := &sessionCounts{}
	reg.set(operational.SessionCount{FabricIndex: 1, Sessions: 2})
	b.obs.sessionCount.Store(&sessionCounterRef{c: reg})
	first, second := &recordingMetrics{}, &recordingMetrics{}
	b.AttachMetrics(first)
	b.recordSessionsOpen(context.Background())
	k := metriclabel.Key(metriclabel.FabricSession(1, metriclabel.CASE))
	b.AttachMetrics(second)
	if got := first.gauge(contract.MetricSessionsOpen); got[k] != 0 || len(got) != 1 {
		t.Errorf("the swapped-out port reads %v, want its set at 0", got)
	}
	if got := second.gauge(contract.MetricSessionsOpen); got[k] != 2 {
		t.Errorf("the swapped-in port reads %v, want the current level 2", got)
	}
	b.AttachMetrics(nil)
	if got := second.gauge(contract.MetricSessionsOpen); got[k] != 0 {
		t.Errorf("the detached port reads %v, want 0", got)
	}
}
