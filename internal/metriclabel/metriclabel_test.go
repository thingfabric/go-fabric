// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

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
	ctx := context.Background()
	name := contract.MetricSubscriptionsActive
	g.Set(ctx, m, name, func() []Level { return []Level{{Fabric(1), 2}, {Fabric(2), 1}} })
	if got := m.take(); len(got) != 2 {
		t.Fatalf("first: %v", got)
	}
	g.Set(ctx, m, name, func() []Level { return []Level{{Fabric(2), 1}} })
	got := m.take()
	if len(got) != 2 || got[1] != name+"{matter.fabric_index=1}=0" {
		t.Fatalf("after fabric 1 emptied: %v", got)
	}
	g.Set(ctx, m, name, func() []Level { return []Level{{Fabric(2), 1}} })
	if got := m.take(); len(got) != 1 {
		t.Fatalf("fabric 1 reported at 0 again: %v", got)
	}
	g.Set(ctx, nil, name, func() []Level { t.Fatal("read without a port"); return nil })
	g.Zero(ctx, m, name)
	if got := m.take(); len(got) != 1 || got[0] != name+"{matter.fabric_index=2}=0" {
		t.Fatalf("Zero: %v", got)
	}
	g.Zero(ctx, m, name)
	if got := m.take(); len(got) != 0 {
		t.Fatalf("a second Zero: %v", got)
	}
}
