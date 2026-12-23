// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package expvarmetrics_test

import (
	"context"
	"encoding/json"
	"expvar"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	expvarmetrics "thingfabric.dev/go-fabric/node/metrics/expvar"
)

// roundTripRunA8 numbers the runs of TestRoundTrip in one process: expvar
// registration is process-global and permanent, so each run (go test
// -count=N) publishes under a prefix of its own.
var roundTripRunA8 atomic.Int64

// TestRoundTrip: every name of the set is published at zero, a counter
// adds and a gauge sets, and expvar's own view (what /debug/vars serves)
// reads the same values; a second New with the prefix shares them.
func TestRoundTrip(t *testing.T) {
	prefix := "cbtest" + strconv.FormatInt(roundTripRunA8.Add(1), 10) + "."
	m := expvarmetrics.New(prefix)
	for _, name := range contract.MetricNames() {
		v := expvar.Get(prefix + name)
		if v == nil {
			t.Fatalf("%s not published", name)
		}
		if v.String() != "0" {
			t.Errorf("%s = %s before any event", name, v.String())
		}
	}
	m.Counter(context.Background(), contract.MetricIMReceived, 2)
	m.Counter(context.Background(), contract.MetricIMReceived, 3)
	m.Gauge(context.Background(), contract.MetricSessionsOpen, 4)
	m.Gauge(context.Background(), contract.MetricSessionsOpen, 1)
	m.Counter(context.Background(), "custom.name", 1)
	var got int64
	if err := json.Unmarshal([]byte(expvar.Get(prefix+contract.MetricIMReceived).String()), &got); err != nil || got != 5 {
		t.Errorf("im.received = %d (%v), want 5", got, err)
	}
	if v := m.Value(contract.MetricSessionsOpen); v != 1 {
		t.Errorf("sessions.open = %d, want 1", v)
	}
	if expvar.Get(prefix+"custom.name") == nil {
		t.Error("a name outside the set is not published on first use")
	}
	again := expvarmetrics.New(prefix)
	if v := again.Value(contract.MetricIMReceived); v != 5 {
		t.Errorf("a second New sees im.received = %d, want the shared 5", v)
	}
	expvar.NewString(prefix + "other")
	if v := again.Value("other"); v != 0 {
		t.Errorf("a name taken by another type = %d", v)
	}
}

// TestAttributeSets: a name with attributes keeps its total and publishes
// one entry per attribute set under name + BySuffix, keyed by the set's
// canonical form; a counter's total is the sum of its deltas, a gauge's
// the sum of its sets' current levels; the Map of every name with
// attributes is published empty by New, and a name without them has none.
func TestAttributeSets(t *testing.T) {
	prefix := "cbtest" + strconv.FormatInt(roundTripRunA8.Add(1), 10) + "."
	m := expvarmetrics.New(prefix)
	for _, name := range contract.MetricNames() {
		by := expvar.Get(prefix + name + expvarmetrics.BySuffix)
		if (by != nil) != (contract.MetricAttributeKeys(name) != nil) {
			t.Errorf("%s: map published %v, attribute keys %v", name, by != nil, contract.MetricAttributeKeys(name))
		}
		if by != nil && by.String() != "{}" {
			t.Errorf("%s%s = %s before any event", name, expvarmetrics.BySuffix, by.String())
		}
	}
	ctx := context.Background()
	f1case := []slog.Attr{slog.Int(contract.TraceFabricIndex, 1), slog.String(contract.TraceSessionType, contract.MetricSessionCASE)}
	f2case := []slog.Attr{slog.Int(contract.TraceFabricIndex, 2), slog.String(contract.TraceSessionType, contract.MetricSessionCASE)}
	m.Counter(ctx, contract.MetricIMReceived, 2, f1case...)
	m.Counter(ctx, contract.MetricIMReceived, 3, f2case...)
	m.Counter(ctx, contract.MetricIMReceived, 1, f1case...)
	if v := m.Value(contract.MetricIMReceived); v != 6 {
		t.Errorf("im.received total = %d, want 6", v)
	}
	if v := m.ValueOf(contract.MetricIMReceived, f1case...); v != 3 {
		t.Errorf("im.received of fabric 1 = %d, want 3", v)
	}
	var by map[string]int64
	if err := json.Unmarshal([]byte(expvar.Get(prefix+contract.MetricIMReceived+expvarmetrics.BySuffix).String()), &by); err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{
		"matter.fabric_index=1,matter.session_type=case": 3,
		"matter.fabric_index=2,matter.session_type=case": 3,
	}
	if len(by) != len(want) || by["matter.fabric_index=1,matter.session_type=case"] != 3 || by["matter.fabric_index=2,matter.session_type=case"] != 3 {
		t.Errorf("im.received%s = %v, want %v", expvarmetrics.BySuffix, by, want)
	}
	// A gauge per set: the total is the sum of the current levels.
	m.Gauge(ctx, contract.MetricSessionsOpen, 2, f1case...)
	m.Gauge(ctx, contract.MetricSessionsOpen, 1, f2case...)
	m.Gauge(ctx, contract.MetricSessionsOpen, 1, f1case...)
	if v := m.Value(contract.MetricSessionsOpen); v != 2 {
		t.Errorf("sessions.open total = %d, want 2", v)
	}
	m.Gauge(ctx, contract.MetricSessionsOpen, 0, f2case...)
	if v, f2 := m.Value(contract.MetricSessionsOpen), m.ValueOf(contract.MetricSessionsOpen, f2case...); v != 1 || f2 != 0 {
		t.Errorf("after fabric 2 emptied: total %d, fabric 2 %d; want 1, 0", v, f2)
	}
}

// TestSharedPrefixTotalsAreSums: two ports of one prefix, written
// concurrently, keep every labelled total equal to the sum of its map.
func TestSharedPrefixTotalsAreSums(t *testing.T) {
	prefix := "cbtest" + strconv.FormatInt(roundTripRunA8.Add(1), 10) + "."
	a, b := expvarmetrics.New(prefix), expvarmetrics.New(prefix)
	ctx := context.Background()
	set := func(f int) []slog.Attr {
		return []slog.Attr{slog.Int(contract.TraceFabricIndex, f), slog.String(contract.TraceSessionType, contract.MetricSessionCASE)}
	}
	var wg sync.WaitGroup
	for i, m := range []*expvarmetrics.Metrics{a, b, a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 200 {
				m.Counter(ctx, contract.MetricIMSent, 1, set(i%2+1)...)
				m.Gauge(ctx, contract.MetricSessionsOpen, int64(j%5), set(i+1)...)
			}
		}()
	}
	wg.Wait()
	for _, name := range []string{contract.MetricIMSent, contract.MetricSessionsOpen} {
		var by map[string]int64
		if err := json.Unmarshal([]byte(expvar.Get(prefix+name+expvarmetrics.BySuffix).String()), &by); err != nil {
			t.Fatal(err)
		}
		var sum int64
		for _, v := range by {
			sum += v
		}
		if total := a.Value(name); total != sum {
			t.Errorf("%s: total %d, sum of the sets %d (%v)", name, total, sum, by)
		}
	}
	if v := a.Value(contract.MetricIMSent); v != 800 {
		t.Errorf("im.sent = %d, want 800", v)
	}
}

var preexistingRun atomic.Int64

// TestPreexistingVariables: a variable published under a port's full name
// before New is shared when it has the port's type and shadowed when it
// has another (expvar cannot publish twice), and a set never reported
// reads 0.
func TestPreexistingVariables(t *testing.T) {
	prefix := "prevar" + strconv.FormatInt(preexistingRun.Add(1), 10) + "."
	sharedInt := expvar.NewInt(prefix + contract.MetricIMReceived)
	expvar.NewString(prefix + contract.MetricIMSent)
	sharedMap := expvar.NewMap(prefix + contract.MetricSessionsOpen + expvarmetrics.BySuffix)
	expvar.NewString(prefix + contract.MetricSubscriptionsActive + expvarmetrics.BySuffix)

	m := expvarmetrics.New(prefix)
	ctx := context.Background()
	fc := []slog.Attr{slog.Int(contract.TraceFabricIndex, 1), slog.String(contract.TraceSessionType, contract.MetricSessionCASE)}
	if got := m.ValueOf(contract.MetricSessionsOpen, fc...); got != 0 {
		t.Fatalf("ValueOf a set never reported = %d, want 0", got)
	}
	m.Counter(ctx, contract.MetricIMReceived, 2, fc...)
	m.Counter(ctx, contract.MetricIMSent, 3, fc...)
	m.Gauge(ctx, contract.MetricSessionsOpen, 4, fc...)
	m.Gauge(ctx, contract.MetricSubscriptionsActive, 5, fc[0])

	if got := sharedInt.Value(); got != 2 {
		t.Fatalf("shared Int = %d, want 2", got)
	}
	if got := m.ValueOf(contract.MetricIMSent, fc...); got != 3 {
		t.Fatalf("im.sent beside a shadowed String = %d, want 3", got)
	}
	if v, ok := sharedMap.Get("matter.fabric_index=1,matter.session_type=case").(*expvar.Int); !ok || v.Value() != 4 {
		t.Fatalf("shared Map entry = %v, want 4", sharedMap.Get("matter.fabric_index=1,matter.session_type=case"))
	}
	if got := m.ValueOf(contract.MetricSubscriptionsActive, fc[0]); got != 5 {
		t.Fatalf("subscriptions.active beside a shadowed String = %d, want 5", got)
	}
}
