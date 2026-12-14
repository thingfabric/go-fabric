// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package pairsignal_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// TestTraceMarks: marks land on their element only, the handler's run
// adds up, an untraced context and a nil trace are no-ops, and the trace
// is bounded.
func TestTraceMarks(t *testing.T) {
	now := time.Unix(0, 0)
	ctx, tr := pairsignal.WithTrace(context.Background(), func() time.Time { return now })
	pairsignal.MarkOrigin(ctx, 1, 6, 1, pairsignal.OriginACL)
	done := pairsignal.BeginHandler(ctx, 2, 6, 2)
	now = now.Add(3 * time.Second)
	done()
	pairsignal.MarkHandlerError(ctx, 2, 6, 2, pairsignal.OriginHost, true, "socket closed")
	if m, ok := tr.Of(1, 6, 1); !ok || m.Origin != pairsignal.OriginACL || m.Handler != 0 {
		t.Errorf("element 1: %+v %v", m, ok)
	}
	if m, ok := tr.Of(2, 6, 2); !ok || m.Origin != pairsignal.OriginHost || !m.HostError || m.Handler != 3*time.Second || m.Text != "socket closed" {
		t.Errorf("element 2: %+v %v", m, ok)
	}
	if _, ok := tr.Of(1, 6, 2); ok {
		t.Error("an unmarked element has a mark")
	}
	// No trace: nothing happens, nothing panics.
	pairsignal.MarkOrigin(context.Background(), 1, 6, 1, pairsignal.OriginPath)
	pairsignal.BeginHandler(context.Background(), 1, 6, 1)()
	var nilTrace *pairsignal.Trace
	if _, ok := nilTrace.Of(1, 6, 1); ok {
		t.Error("a nil trace has a mark")
	}
	for i := range 300 {
		pairsignal.MarkOrigin(ctx, uint16(10+i), 6, 1, pairsignal.OriginPath)
	}
	if _, ok := tr.Of(10+290, 6, 1); ok {
		t.Error("the trace grew past its bound")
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
