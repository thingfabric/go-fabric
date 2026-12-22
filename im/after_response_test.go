// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"
	"testing"
)

// TestAfterResponse pins the deferral contract: without an AfterResponse
// nothing is registered, with one the work runs once, in order, on Run.
func TestAfterResponse(t *testing.T) {
	t.Parallel()
	if DeferAfterResponse(context.Background(), func() {}) {
		t.Fatal("registered without an AfterResponse")
	}
	a := &AfterResponse{}
	ctx := WithAfterResponse(context.Background(), a)
	var got []int
	for i := range 3 {
		if !DeferAfterResponse(ctx, func() { got = append(got, i) }) {
			t.Fatal("not registered")
		}
	}
	if len(got) != 0 {
		t.Fatal("deferred work ran before Run")
	}
	a.Run()
	a.Run()
	if len(got) != 3 || got[0] != 0 || got[2] != 2 {
		t.Fatalf("ran %v, want [0 1 2] once", got)
	}
	// Once the response is out nothing is deferred until after it: the
	// caller is told to do the work itself. A context outlives its
	// interaction — the fail-safe timer an ArmFailSafe starts hands its
	// expiry hooks that command's context — and work registered then
	// would never run.
	if DeferAfterResponse(ctx, func() { got = append(got, 99) }) {
		t.Fatal("registered after the response was sent")
	}
	a.Run()
	if len(got) != 3 {
		t.Fatalf("ran %v after a refused registration, want the first three alone", got)
	}
}
