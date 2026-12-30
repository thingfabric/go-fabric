// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec/powersource"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestQuieterAttributeReportsThroughItsThrottleParityMatterJS: PowerSource's
// BatPercentRemaining is quieter with a ten-second interval
// (PowerSourceServer.ts:25-34 at 2fc8945be, the definition's QuietInterval).
// Its first change is reported at once; three more inside the interval
// reach the change listeners at once and the wire once, when the interval
// has passed. Each stored change advances the DataVersion at the change —
// matter.js advances it at the commit for every noted property
// (Datasource.ts:1662-1673) and on the quiet emit only for a dynamic one
// (ServerBehaviorBacking.ts:262 → Datasource.ts:845-854) — so the emit adds
// none; a Source-computed change (MarkQuietChanged) advances it at the
// emit. MatterClose drops a held report.
func TestQuieterAttributeReportsThroughItsThrottleParityMatterJS(t *testing.T) {
	t.Parallel()
	if a := powersource.Definition(versiontest.Profile()).Attribute(powersource.AttrBatPercentRemaining); a.QuietInterval != 10*time.Second {
		t.Fatalf("BatPercentRemaining QuietInterval %v, want 10s", a.QuietInterval)
	}
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	srv, err := specserver.New(powersource.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(powersource.FeatureBattery), Attributes: []datatype.AttributeID{powersource.AttrBatPercentRemaining}}, specserver.Config{Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	var changes, reports int
	srv.OnAttributeChange(func(context.Context, contract.Change) { changes++ })
	srv.OnAttributeReport(func(context.Context, contract.Change) { reports++ })
	v0 := srv.MatterDataVersion()
	set := func(p uint8) {
		t.Helper()
		if err := srv.Set(context.Background(), powersource.AttrBatPercentRemaining, p); err != nil {
			t.Fatal(err)
		}
	}
	set(200)
	if changes != 1 || reports != 1 || srv.MatterDataVersion() != v0+1 {
		t.Fatalf("first change: %d changes, %d reports, version +%d; want 1, 1, +1", changes, reports, srv.MatterDataVersion()-v0)
	}
	clk.Advance(time.Second)
	set(198)
	set(196)
	set(194)
	if changes != 4 || reports != 1 || srv.MatterDataVersion() != v0+4 {
		t.Fatalf("inside the interval: %d changes, %d reports, version +%d; want 4, 1, +4 (one per stored change)", changes, reports, srv.MatterDataVersion()-v0)
	}
	clk.Advance(9 * time.Second)
	if reports != 2 || srv.MatterDataVersion() != v0+4 {
		t.Fatalf("after the interval: %d reports, version +%d; want 2, +4 (the emit adds none)", reports, srv.MatterDataVersion()-v0)
	}
	if err := srv.MarkChanged(context.Background(), powersource.AttrBatPercentRemaining); !errors.Is(err, specserver.ErrNotReportable) {
		t.Errorf("MarkChanged of a quieter attribute: %v", err)
	}
	clk.Advance(time.Second)
	if err := srv.MarkQuietChanged(context.Background(), powersource.AttrBatPercentRemaining); err != nil {
		t.Fatal(err)
	}
	if changes != 5 || reports != 2 || srv.MatterDataVersion() != v0+4 {
		t.Fatalf("MarkQuietChanged inside the interval: %d changes, %d reports, version +%d; want 5, 2, +4", changes, reports, srv.MatterDataVersion()-v0)
	}
	clk.Advance(10 * time.Second)
	if reports != 3 || srv.MatterDataVersion() != v0+5 {
		t.Fatalf("MarkQuietChanged's emit: %d reports, version +%d; want 3, +5 (a computed change advances at the emit)", reports, srv.MatterDataVersion()-v0)
	}
	clk.Advance(time.Second)
	set(190)
	_ = srv.MatterClose(context.Background())
	clk.Advance(time.Minute)
	if reports != 3 || srv.MatterDataVersion() != v0+6 {
		t.Errorf("after MatterClose: %d reports, version +%d; want the held report dropped, the change's advance kept", reports, srv.MatterDataVersion()-v0)
	}
	if err := srv.MarkQuietChanged(context.Background(), powersource.AttrBatChargeLevel); !errors.Is(err, specserver.ErrNotReportable) {
		t.Errorf("MarkQuietChanged of an attribute without Q: %v", err)
	}
}
