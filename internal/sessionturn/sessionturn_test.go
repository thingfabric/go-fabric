// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sessionturn

import (
	"context"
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
