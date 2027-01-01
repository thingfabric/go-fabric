// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sessionturn

import (
	"context"
	"slices"
	"testing"
)

// Leave releases the turn the context carries, once however often it is
// called; a context without a turn releases nothing.
func TestLeave(t *testing.T) {
	t.Parallel()
	Leave(context.Background()) // no turn: no-op, no panic

	calls := 0
	ctx := With(context.Background(), func() { calls++ })
	Leave(ctx)
	Leave(ctx)
	if calls != 1 {
		t.Fatalf("release ran %d times, want 1", calls)
	}
}

// A nil release carries no turn: With returns the context as given, and
// leaving it is a no-op.
func TestLeaveNilRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	got := With(ctx, nil)
	if got != ctx {
		t.Fatal("With(ctx, nil) carries a turn")
	}
	Leave(got)
}

// Leave reports whether the turn holds nobody up any more: always, but for a
// kept one, which it does not release.
func TestKeep(t *testing.T) {
	t.Parallel()
	calls := 0
	ctx := With(context.Background(), func() { calls++ })
	if Leave(Keep(ctx)) || calls != 0 {
		t.Fatalf("a kept turn was released (%d)", calls)
	}
	for range 2 {
		if !Leave(ctx) || calls != 1 {
			t.Fatalf("release ran %d times, want 1, and Leave reporting it each time", calls)
		}
	}
	if !Leave(context.Background()) {
		t.Fatal("a context without a turn holds somebody up")
	}
}

// TestOverdue takes a turn its handler may not leave, unless it is never taken, and
// first lets go of what the handler withholds.
func TestOverdue(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		keep  func(context.Context) context.Context
		leave bool
		taken bool
	}{
		"plain":          {func(ctx context.Context) context.Context { return ctx }, true, true},
		"kept while due": {KeepWhileDue, false, true},
		"kept":           {Keep, false, false},
	} {
		var calls []string
		ctx := c.keep(With(context.Background(), func() { calls = append(calls, "turn") }))
		ctx = OnOverdue(OnOverdue(ctx, func() { calls = append(calls, "outer") }), func() { calls = append(calls, "inner") })
		want := []string{"inner", "outer"}
		if c.taken {
			want = append(want, "turn")
		}
		if got := Overdue(ctx); got != c.taken || !slices.Equal(calls, want) {
			t.Errorf("%s: Overdue = %v after %v, want %v after %v", name, got, calls, c.taken, want)
		}
		if got := Leave(ctx); got != c.leave {
			t.Errorf("%s: Leave = %v, want %v", name, got, c.leave)
		}
	}
	if !Overdue(context.Background()) {
		t.Error("a context without a turn holds somebody up")
	}
}
