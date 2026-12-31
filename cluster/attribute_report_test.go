// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package cluster_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/contract"
)

var _ contract.AttributeReportNotifier = (*cluster.AttributeChanges)(nil)

// TestAttributeChangesTwoViews: NotifyFrom tells the change and the report
// listeners, ChangedFrom the change listeners alone, ReportFrom the report
// listeners alone — the host's `$Changed` view and the wire's `online`
// view of matter.js's events (packages/node/src/behavior/Events.ts:231-239,
// :269-297) — in registration order across both, with the origin.
func TestAttributeChangesTwoViews(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	var got []string
	record := func(name string) func(context.Context, contract.Change) {
		return func(_ context.Context, ch contract.Change) { got = append(got, name+ch.Origin.String()) }
	}
	unChange := c.OnAttributeChange(record("change:"))
	unReport := c.OnAttributeReport(record("report:"))
	c.NotifyUnstated(t.Context(), contract.OriginHostSet, 1)
	c.ChangedUnstated(t.Context(), contract.OriginCommand, 1)
	c.ReportFrom(t.Context(), contract.OriginControllerWrite, 1)
	c.ChangedUnstated(t.Context(), contract.OriginCommand) // an empty list tells nobody
	unChange()
	unReport()
	unReport()
	c.NotifyUnstated(t.Context(), contract.OriginHostSet, 2)
	want := []string{"change:host set", "report:host set", "change:command", "report:controller write"}
	if !slices.Equal(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
}

// TestQuieterReportsAtOnceWhenTheClockMovedBack: a last report later than
// the clock's now — a device's servers moving from the system clock to the
// node's — is long past: the next change is reported at once, not after
// the distance between the clocks.
func TestQuieterReportsAtOnceWhenTheClockMovedBack(t *testing.T) {
	t.Parallel()
	later := clocktest.New(time.Unix(2000, 0))
	earlier := clocktest.New(time.Unix(1000, 0))
	clk := &switchable{Fake: later}
	reports := 0
	q := &cluster.Quieter{Report: func(context.Context) { reports++ }, Clock: clk}
	q.Changed(context.Background(), false, false) // the first: at once, at 2000 s
	clk.Fake = earlier                            // the clock moves back by 1000 s
	q.Changed(context.Background(), false, false)
	if reports != 2 {
		t.Errorf("%d reports, want 2: the change after the clock moved back at once", reports)
	}
}

// switchable is a clock whose fake can be swapped, as a device's moves
// from the system clock to its node's.
type switchable struct{ *clocktest.Fake }
