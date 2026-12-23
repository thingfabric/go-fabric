// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package pairsignal_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// TestTraceMarks: marks land on their element only, the handler's run
// adds up, an untraced context and a nil trace are no-ops, and the trace
// is bounded and counts what it left out.
func TestTraceMarks(t *testing.T) {
	now := time.Unix(0, 0)
	ctx, tr := pairsignal.WithTrace(context.Background(), func() time.Time { return now })
	pairsignal.Enter(ctx, 0)
	pairsignal.MarkOrigin(ctx, 1, 6, 1, pairsignal.OriginACL)
	pairsignal.Answered(ctx, 1)
	pairsignal.Enter(ctx, 1)
	done := pairsignal.BeginHandler(ctx, 2, 6, 2)
	now = now.Add(3 * time.Second)
	done()
	pairsignal.MarkHandlerError(ctx, 2, 6, 2, pairsignal.OriginHost, true, "socket closed")
	pairsignal.Answered(ctx, 1)
	if m, ok := tr.Of(0, 1, 6, 1); !ok || m.Origin != pairsignal.OriginACL || m.Handler != 0 {
		t.Errorf("element 1: %+v %v", m, ok)
	}
	if m, ok := tr.Of(1, 2, 6, 2); !ok || m.Origin != pairsignal.OriginHost || !m.HostError || m.Handler != 3*time.Second || m.Text != "socket closed" {
		t.Errorf("element 2: %+v %v", m, ok)
	}
	if _, ok := tr.Of(0, 1, 6, 2); ok {
		t.Error("an unmarked element has a mark")
	}
	if i, ok := tr.IndexOf(1); !ok || i != 1 {
		t.Errorf("IndexOf(1) = %d %v, want 1", i, ok)
	}
	if _, ok := tr.IndexOf(2); ok {
		t.Error("an entry nothing appended has an index")
	}
	if _, ok := tr.End(); ok {
		t.Error("an interaction nothing ended has an end origin")
	}
	pairsignal.MarkEnd(ctx, pairsignal.OriginValidation)
	if o, ok := tr.End(); !ok || o != pairsignal.OriginValidation {
		t.Errorf("End() = %q %v", o, ok)
	}
	// No trace: nothing happens, nothing panics.
	pairsignal.Enter(context.Background(), 3)
	pairsignal.Answered(context.Background(), 1)
	pairsignal.MarkEnd(context.Background(), pairsignal.OriginMessage)
	pairsignal.MarkOrigin(context.Background(), 1, 6, 1, pairsignal.OriginPath)
	pairsignal.BeginHandler(context.Background(), 1, 6, 1)()
	var nilTrace *pairsignal.Trace
	if _, ok := nilTrace.Of(0, 1, 6, 1); ok {
		t.Error("a nil trace has a mark")
	}
	if _, ok := nilTrace.IndexOf(0); ok || nilTrace.Dropped() != 0 {
		t.Error("a nil trace answers")
	}
	if _, ok := nilTrace.End(); ok {
		t.Error("a nil trace has an end")
	}
	for i := range 300 {
		pairsignal.MarkOrigin(ctx, uint16(10+i), 6, 1, pairsignal.OriginPath)
	}
	pairsignal.Answered(ctx, 300)
	if _, ok := tr.Of(1, 10+290, 6, 1); ok {
		t.Error("the trace grew past its bound")
	}
	if got := tr.Dropped(); got != 300-254+300-254 {
		t.Errorf("Dropped() = %d", got)
	}
}

// TestTraceTwoElementsOneAttribute: two data elements of one request on
// the same attribute keep a mark each.
func TestTraceTwoElementsOneAttribute(t *testing.T) {
	ctx, tr := pairsignal.WithTrace(context.Background(), time.Now)
	pairsignal.Enter(ctx, 0)
	pairsignal.MarkHandlerError(ctx, 1, 0x1F, 0, pairsignal.OriginHost, true, "first")
	pairsignal.Enter(ctx, 1)
	pairsignal.MarkOrigin(ctx, 1, 0x1F, 0, pairsignal.OriginMessage)
	a, _ := tr.Of(0, 1, 0x1F, 0)
	b, _ := tr.Of(1, 1, 0x1F, 0)
	if a.Origin != pairsignal.OriginHost || a.Text != "first" || b.Origin != pairsignal.OriginMessage || b.Text != "" || b.HostError {
		t.Errorf("marks %+v / %+v share", a, b)
	}
}

func TestCanon(t *testing.T) {
	type nullable struct {
		Value uint8
		Null  bool
	}
	lvl := uint8(128)
	for _, c := range []struct {
		v    any
		want string
		ok   bool
	}{
		{true, "true", true},
		{uint8(5), "5", true},
		{"x", "x", true},
		{&lvl, "128", true},
		{(*uint8)(nil), "null", true},
		{nil, "null", true},
		{nullable{Value: 7}, "7", true},
		{nullable{Null: true}, "null", true},
		{[]int{1}, "", false},
		{struct{ A int }{1}, "", false},
	} {
		got, ok := pairsignal.Canon(c.v)
		if got != c.want || ok != c.ok {
			t.Errorf("Canon(%#v) = %q %v, want %q %v", c.v, got, ok, c.want, c.ok)
		}
	}
}
