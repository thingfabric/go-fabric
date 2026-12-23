// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package metriclabel

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// gaugeCalls records the gauge calls it is given, in order.
type gaugeCalls struct {
	mu    sync.Mutex
	calls []string
}

func (*gaugeCalls) Counter(context.Context, string, int64, ...slog.Attr) {}

func (g *gaugeCalls) Gauge(_ context.Context, name string, value int64, attrs ...slog.Attr) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, name+"{"+Key(attrs)+"}="+slog.Int64Value(value).String())
}

func (g *gaugeCalls) take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.calls
	g.calls = nil
	return out
}

// TestSetsAndKeys: the precomputed sets carry the table's keys in its
// order and are shared between calls; the canonical key joins them.
func TestSetsAndKeys(t *testing.T) {
	t.Parallel()
	fs := FabricSession(3, CASE)
	if err := Check(contract.MetricIMReceived, fs); err != nil {
		t.Error(err)
	}
	if &FabricSession(3, CASE)[0] != &fs[0] {
		t.Error("the set is rebuilt per call")
	}
	if got := Key(fs); got != "matter.fabric_index=3,matter.session_type=case" {
		t.Errorf("Key = %q", got)
	}
	if err := Check(contract.MetricSubscriptionsActive, Fabric(datatype.NoFabric)); err != nil {
		t.Error(err)
	}
	if err := Check(contract.MetricMRPRetransmits, Session(Unsecured)); err != nil {
		t.Error(err)
	}
	if err := Check(contract.MetricPanicsRecovered, nil); err != nil {
		t.Error(err)
	}
	if Check(contract.MetricIMReceived, Session(CASE)) == nil {
		t.Error("a set off the table passed")
	}
	if Check(contract.MetricSessionsOpen, []slog.Attr{fs[1], fs[0]}) == nil {
		t.Error("the keys out of order passed")
	}
	for typ, want := range map[SessionType]string{
		Unknown: "unknown", Unsecured: "unsecured", PASE: "pase", CASE: "case", Group: "group",
	} {
		if typ.String() != want {
			t.Errorf("%d = %q, want %q", typ, typ.String(), want)
		}
	}
	if OfAuthMode(datatype.AuthModeNone) != Unknown || OfAuthMode(datatype.AuthModePASE) != PASE ||
		OfAuthMode(datatype.AuthModeCASE) != CASE || OfAuthMode(datatype.AuthModeGroup) != Group {
		t.Error("OfAuthMode")
	}
	if OfSession(false, datatype.AuthModeNone) != Unsecured || OfSession(true, datatype.AuthModeCASE) != CASE ||
		OfSession(true, datatype.AuthModeNone) != Unknown {
		t.Error("OfSession")
	}
}

// TestGaugeSetsAndZeroes: each set is reported at its level; a set that
// leaves the snapshot is reported at 0 once; Zero reports every set
// still up at 0; a nil port reports nothing.
func TestGaugeSetsAndZeroes(t *testing.T) {
	t.Parallel()
	var g Gauge
	m := &gaugeCalls{}
	p := &Port{M: m}
	ctx := context.Background()
	name := contract.MetricSubscriptionsActive
	g.Set(ctx, p, name, func() []Level { return []Level{{Fabric(1), 2}, {Fabric(2), 1}} })
	if got := m.take(); len(got) != 2 {
		t.Fatalf("first: %v", got)
	}
	g.Set(ctx, p, name, func() []Level { return []Level{{Fabric(2), 1}} })
	got := m.take()
	if len(got) != 2 || got[1] != name+"{matter.fabric_index=1}=0" {
		t.Fatalf("after fabric 1 emptied: %v", got)
	}
	g.Set(ctx, p, name, func() []Level { return []Level{{Fabric(2), 1}} })
	if got := m.take(); len(got) != 1 {
		t.Fatalf("fabric 1 reported at 0 again: %v", got)
	}
	g.Set(ctx, nil, name, func() []Level { t.Fatal("read without a port"); return nil })
	g.Zero(ctx, name)
	if got := m.take(); len(got) != 1 || got[0] != name+"{matter.fabric_index=2}=0" {
		t.Fatalf("Zero: %v", got)
	}
	g.Zero(ctx, name)
	if got := m.take(); len(got) != 0 {
		t.Fatalf("a second Zero: %v", got)
	}
}

// TestGaugePortSwap: a gauge whose sets went to one port and is then set
// on another reports them at 0 on the first before it reports the levels
// on the second.
func TestGaugePortSwap(t *testing.T) {
	t.Parallel()
	var g Gauge
	ctx := context.Background()
	name := contract.MetricSubscriptionsActive
	a, b := &gaugeCalls{}, &gaugeCalls{}
	pa, pb := &Port{M: a}, &Port{M: b}
	g.Set(ctx, pa, name, func() []Level { return []Level{{Fabric(1), 2}} })
	a.take()
	g.Set(ctx, pb, name, func() []Level { return []Level{{Fabric(1), 2}} })
	if got := a.take(); len(got) != 1 || got[0] != name+"{matter.fabric_index=1}=0" {
		t.Errorf("the old port got %v, want its set at 0", got)
	}
	if got := b.take(); len(got) != 1 || got[0] != name+"{matter.fabric_index=1}=2" {
		t.Errorf("the new port got %v", got)
	}
}

// TestKeyOfAPrecomputedSetDoesNotAllocate: the canonical key of a set
// this package built is its registered string; a copy of the set is
// built and equal.
func TestKeyOfAPrecomputedSetDoesNotAllocate(t *testing.T) {
	set := FabricSession(7, PASE)
	if n := testing.AllocsPerRun(100, func() { _ = Key(set) }); n != 0 {
		t.Errorf("Key of a precomputed set allocates %v times", n)
	}
	cp := append([]slog.Attr(nil), set...)
	if Key(cp) != Key(set) {
		t.Errorf("Key of a copy %q, of the set %q", Key(cp), Key(set))
	}
	if Key(set[:1]) != "matter.fabric_index=7" {
		t.Errorf("Key of a prefix of the set = %q", Key(set[:1]))
	}
}

// TestCheckValueKinds: a key with the value kind or range the contract
// does not state fails.
func TestCheckValueKinds(t *testing.T) {
	t.Parallel()
	for _, attrs := range [][]slog.Attr{
		{slog.String(contract.TraceFabricIndex, "1"), slog.String(contract.TraceSessionType, "case")},
		{slog.Uint64(contract.TraceFabricIndex, 1), slog.String(contract.TraceSessionType, "case")},
		{slog.Int(contract.TraceFabricIndex, 255), slog.String(contract.TraceSessionType, "case")},
		{slog.Int(contract.TraceFabricIndex, 1), slog.Int(contract.TraceSessionType, 2)},
		{slog.Int(contract.TraceFabricIndex, 1), slog.String(contract.TraceSessionType, "tcp")},
	} {
		if Check(contract.MetricIMSent, attrs) == nil {
			t.Errorf("%v passed", attrs)
		}
	}
}

// TestOutOfRangeAndForeignSets: a session type out of range is Unknown,
// a set not precomputed here still gets its canonical key, and PortOf
// of no port is none.
func TestOutOfRangeAndForeignSets(t *testing.T) {
	if got, want := Key(FabricSession(1, sessionTypes+3)), Key(FabricSession(1, Unknown)); got != want {
		t.Fatalf("FabricSession out of range = %q, want %q", got, want)
	}
	if got, want := Key(Session(sessionTypes+1)), Key(Session(Unknown)); got != want {
		t.Fatalf("Session out of range = %q, want %q", got, want)
	}
	foreign := []slog.Attr{slog.Int(contract.TraceFabricIndex, 3), slog.String(contract.TraceSessionType, "case")}
	if got := Key(foreign); got != "matter.fabric_index=3,matter.session_type=case" {
		t.Fatalf("Key of a foreign set = %q", got)
	}
	if got := Key(foreign[:1]); got != "matter.fabric_index=3" {
		t.Fatalf("Key of a foreign single = %q", got)
	}
	if got := Key(nil); got != "" {
		t.Fatalf("Key of the empty set = %q, want empty", got)
	}
	if PortOf(nil) != nil {
		t.Fatal("PortOf(nil) != nil")
	}
	if p := PortOf(&gaugeCalls{}); p == nil || p.M == nil {
		t.Fatal("PortOf(m) has no port")
	}
}
