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

var _ contract.AttributeChangeNotifier = (*cluster.AttributeChanges)(nil)

func TestAttributeChangesNotifiesInOrderAndUnsubscribes(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	var got []string
	unA := c.OnAttributeChange(func(_ context.Context, change contract.Change) {
		ids := change.Attributes
		got = append(got, "a"+string(rune('0'+ids[0])))
	})
	c.OnAttributeChange(func(_ context.Context, change contract.Change) {
		ids := change.Attributes
		ids[0] = 9 // a listener's slice is its own
		got = append(got, "b")
	})
	c.NotifyUnstated(t.Context(), contract.OriginUnknown)
	c.NotifyUnstated(t.Context(), contract.OriginUnknown, 1)
	unA()
	unA()
	c.NotifyUnstated(t.Context(), contract.OriginUnknown, 2)
	if want := []string{"a1", "b", "b"}; !slices.Equal(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
}

// TestAttributeChangesTellsBothSetsInOneOrder: change and report listeners
// share one registration order, each sees the changes meant for its set, and
// a notification reaches the listeners registered when it starts: one that
// is stopped or added during it still counts as it was.
func TestAttributeChangesTellsBothSetsInOneOrder(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	var got []string
	var stopLast func()
	c.OnAttributeChange(nil)() // nobody to tell, nothing to remove
	c.OnAttributeReport(func(_ context.Context, change contract.Change) {
		got = append(got, "report1:"+change.Origin.String())
	})
	c.OnAttributeChange(func(context.Context, contract.Change) {
		got = append(got, "change2")
		stopLast()
		c.OnAttributeChange(func(context.Context, contract.Change) { got = append(got, "late") })
	})
	c.OnAttributeReport(func(context.Context, contract.Change) { got = append(got, "report3") })
	stopLast = c.OnAttributeChange(func(context.Context, contract.Change) { got = append(got, "change4") })
	c.ReportFrom(t.Context(), contract.OriginCommand, 1)
	c.NotifyUnstated(t.Context(), contract.OriginCommand, 1)
	c.ChangedUnstated(t.Context(), contract.OriginCommand, 1)
	want := []string{
		"report1:" + contract.OriginCommand.String(), "report3",
		"report1:" + contract.OriginCommand.String(), "change2", "report3", "change4",
		"change2", "late",
	}
	if !slices.Equal(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
}

// TestAttributeChangesContainsAPanic: a listener that panics stops neither
// the listeners after it nor the change, as every observer of the module
// (ADR 0025 principle 8).
func TestAttributeChangesContainsAPanic(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	var got []string
	c.OnAttributeChange(func(context.Context, contract.Change) { panic("a host's listener") })
	c.OnAttributeReport(func(context.Context, contract.Change) { got = append(got, "report") })
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("the panic reached the notifier: %v", r)
			}
		}()
		c.NotifyUnstated(t.Context(), contract.OriginUnknown, 1)
	}()
	if !slices.Equal(got, []string{"report"}) {
		t.Errorf("after a panicking listener: %v, want the report", got)
	}
}

// ctxKey is a host value the change's context carries.
type ctxKey struct{}

// TestAttributeChangesStripsCancellationOnce: every listener gets the
// change's context with its values and without its cancellation and
// deadline — stripped at the notify seam, so a cancelled request never
// keeps a committed change from its listeners — and a nil context
// arrives as a background one.
func TestAttributeChangesStripsCancellationOnce(t *testing.T) {
	t.Parallel()
	var c cluster.AttributeChanges
	var got []context.Context
	c.OnAttributeChange(func(ctx context.Context, _ contract.Change) { got = append(got, ctx) })
	c.OnAttributeReport(func(ctx context.Context, _ contract.Change) { got = append(got, ctx) })
	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), ctxKey{}, "surface"), time.Hour)
	cancel()
	c.NotifyUnstated(ctx, contract.OriginCommand, 1)
	//nolint:staticcheck // a nil context is what the guard is for
	c.ReportFrom(nil, contract.OriginCommand, 1)
	if len(got) != 3 {
		t.Fatalf("%d calls, want 3", len(got))
	}
	for i, ctx := range got[:2] {
		if ctx.Err() != nil || ctx.Done() != nil {
			t.Errorf("listener %d: the context carries the cancellation", i)
		}
		if _, ok := ctx.Deadline(); ok {
			t.Errorf("listener %d: the context carries the deadline", i)
		}
		if ctx.Value(ctxKey{}) != "surface" {
			t.Errorf("listener %d: the context lost the host's value", i)
		}
	}
	if got[2] == nil {
		t.Error("a nil context reached a listener")
	}
}

// TestQuieterMirrorsMatterJSQuietEvent walks the QuietObservable rules: a
// change from or to null reports at once, the first non-null change
// reports at once, a change within a second of the last report is held
// and reported once with the latest value when the second is up.
func TestQuieterMirrorsMatterJSQuietEvent(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1000, 0))
	reports := 0
	q := &cluster.Quieter{Report: func(context.Context) { reports++ }, Clock: clk}

	q.Changed(context.Background(), true, false) // null → 60: now
	if reports != 1 {
		t.Fatalf("null → value: %d reports, want 1", reports)
	}
	clk.Advance(100 * time.Millisecond)
	q.Changed(context.Background(), false, false) // 60 → 59 within the second: held
	q.Changed(context.Background(), false, false) // 59 → 58: still held, one timer
	if armed := clk.Armed(); reports != 1 || len(armed) != 1 || armed[0] != 900*time.Millisecond {
		t.Fatalf("held changes: %d reports, timers %v", reports, armed)
	}
	clk.Advance(900 * time.Millisecond)
	if reports != 2 {
		t.Fatalf("after the interval: %d reports, want 2", reports)
	}
	if n := clk.Pending(); n != 0 { // the report went out; nothing is held
		t.Fatalf("%d timers armed after the held report", n)
	}
	clk.Advance(1001 * time.Millisecond)
	q.Changed(context.Background(), false, false) // more than a second later: now
	if reports != 3 {
		t.Fatalf("after a quiet second: %d reports, want 3", reports)
	}
	clk.Advance(10 * time.Millisecond)
	q.Changed(context.Background(), false, false) // held …
	q.Changed(context.Background(), false, true)  // … then to null: now, and the held one is dropped
	if reports != 4 {
		t.Fatalf("value → null: %d reports, want 4", reports)
	}
	clk.Advance(time.Second)
	if reports != 4 || clk.Pending() != 0 {
		t.Fatalf("a timer superseded by an immediate report fired: %d reports, %d armed", reports, clk.Pending())
	}
}

// TestQuieterTakesItsInterval: a throttle given an interval holds a change
// for that interval instead of [cluster.QuietMinimumInterval] — matter.js
// sets minimumEmitInterval to Seconds(10) on PowerSource's
// BatPercentRemaining, BatTimeRemaining and BatTimeToFullCharge
// (packages/node/src/behaviors/power-source/PowerSourceServer.ts:25-34 at
// 2fc8945be).
func TestQuieterTakesItsInterval(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1000, 0))
	reports := 0
	q := &cluster.Quieter{Report: func(context.Context) { reports++ }, Clock: clk, Interval: 10 * time.Second}
	q.Changed(context.Background(), false, false) // the first report: now
	clk.Advance(2 * time.Second)
	q.Changed(context.Background(), false, false) // within ten seconds: held, though past one
	if armed := clk.Armed(); reports != 1 || len(armed) != 1 || armed[0] != 8*time.Second {
		t.Fatalf("held change: %d reports, timers %v, want 1 and one at 8s", reports, armed)
	}
	clk.Advance(8 * time.Second)
	if reports != 2 {
		t.Fatalf("after the interval: %d reports, want 2", reports)
	}
	clk.Advance(10*time.Second + time.Millisecond)
	q.Changed(context.Background(), false, false) // more than ten seconds later: now
	if reports != 3 {
		t.Fatalf("after a quiet interval: %d reports, want 3", reports)
	}
}

// TestQuieterDefaultsToTheWallClock lets the real timer deliver a held
// report.
func TestQuieterDefaultsToTheWallClock(t *testing.T) {
	t.Parallel()
	done := make(chan struct{}, 2)
	q := &cluster.Quieter{Report: func(context.Context) { done <- struct{}{} }}
	q.Changed(context.Background(), false, false)
	<-done
	q.Changed(context.Background(), false, false)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the held report never went out")
	}
}

// TestQuieterEmitNow is matter.js QuietObservable.emitNow, which a
// transition calls when it ends: a held report goes out at once (and its
// timer no longer fires), and with nothing held nothing is reported.
func TestQuieterEmitNow(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1000, 0))
	reports := 0
	q := &cluster.Quieter{Report: func(context.Context) { reports++ }, Clock: clk}

	q.EmitNow()
	if reports != 0 {
		t.Fatalf("EmitNow with nothing held: %d reports", reports)
	}
	q.Changed(context.Background(), false, false) // first change: now
	clk.Advance(200 * time.Millisecond)
	q.Changed(context.Background(), false, false) // held
	q.EmitNow()
	if reports != 2 {
		t.Fatalf("EmitNow with a held change: %d reports, want 2", reports)
	}
	if n := clk.Pending(); n != 0 {
		t.Fatalf("EmitNow left the held report's timer armed (%d)", n)
	}
	q.EmitNow()
	if reports != 2 {
		t.Fatalf("the superseded timer or a second EmitNow reported: %d", reports)
	}
	clk.Advance(300 * time.Millisecond)
	q.Changed(context.Background(), false, false) // within a second of the EmitNow report: held
	if reports != 2 {
		t.Fatalf("EmitNow did not count as the last report: %d", reports)
	}
}

// TestQuieterStop: Stop disarms a held report and drops it without
// reporting; the throttle stays usable (the quiesce of a server with a
// quieter attribute).
func TestQuieterStop(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1000, 0))
	reports := 0
	q := &cluster.Quieter{Report: func(context.Context) { reports++ }, Clock: clk}
	q.Stop() // nothing armed: a no-op
	q.Changed(context.Background(), true, false)
	q.Changed(context.Background(), false, false) // held
	if n := clk.Pending(); n != 1 || reports != 1 {
		t.Fatalf("held change: %d timers, %d reports", n, reports)
	}
	q.Stop()
	clk.Advance(time.Minute)
	if n := clk.Pending(); n != 0 || reports != 1 {
		t.Fatalf("after Stop: %d timers, %d reports; want 0 and 1", n, reports)
	}
	q.Changed(context.Background(), false, false) // usable again: a minute later it reports at once
	if reports != 2 {
		t.Fatalf("after Stop the next change: %d reports, want 2", reports)
	}
}

// quieterCtxKey marks the change a [cluster.Quieter] report carries.
type quieterCtxKey struct{}

// TestQuieterReportsUnderTheLatestChangesContext: a report goes out under
// the context of the latest change it carries — at once, deferred by the
// timer and by EmitNow — with that change's host values and without its
// cancellation, so a report deferred past the end of the request that
// changed the value is not cancelled with it; a deferred one has the
// module's request values masked (hostcall.Enter).
func TestQuieterReportsUnderTheLatestChangesContext(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1000, 0))
	var got []context.Context
	q := &cluster.Quieter{Report: func(ctx context.Context) { got = append(got, ctx) }, Clock: clk}
	change := func(v string, wasNull bool) {
		ctx := contract.WithOrigin(context.WithValue(t.Context(), quieterCtxKey{}, v), contract.OriginControllerWrite)
		ctx, cancel := context.WithCancel(ctx)
		q.Changed(ctx, wasNull, false)
		cancel()
	}
	change("first", true) // at once
	change("held", false) // held …
	change("latest", false)
	clk.Advance(time.Second) // … the timer reports the latest
	change("emitted", false) // held again …
	q.EmitNow()              // … EmitNow reports it
	want := []string{"first", "latest", "emitted"}
	if len(got) != len(want) {
		t.Fatalf("got %d reports, want %d", len(got), len(want))
	}
	for i, ctx := range got {
		if v := ctx.Value(quieterCtxKey{}); v != want[i] {
			t.Errorf("report %d carries %v, want %s", i, v, want[i])
		}
		if ctx.Err() != nil {
			t.Errorf("report %d: context cancelled (%v); a report's context carries no cancellation", i, ctx.Err())
		}
		// A module request value: whole at once, masked once deferred.
		wantOrigin := contract.OriginHostSet
		if i == 0 {
			wantOrigin = contract.OriginControllerWrite
		}
		if o := contract.OriginFrom(ctx); o != wantOrigin {
			t.Errorf("report %d: OriginFrom = %v, want %v", i, o, wantOrigin)
		}
	}
	q.Changed(nil, true, false) //nolint:staticcheck // a nil ctx is Background
	if len(got) != 4 || got[3] == nil {
		t.Fatalf("a nil ctx: %d reports, last %v; want a fourth under Background", len(got), got[len(got)-1])
	}
}
