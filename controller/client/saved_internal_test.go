// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
)

// TestSaveNoCallerEndsIsBounded: a save under a context no caller ends gives up
// on a store that hangs, after storeWait.
func TestSaveNoCallerEndsIsBounded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		n := &Node{clock: clk}
		hangs := &storeWrite{done: make(chan struct{})}
		got := make(chan error, 1)
		go func() { got <- n.saved(context.Background(), hangs.wait) }()
		synctest.Wait()
		if len(got) != 0 {
			t.Fatalf("the save ended before its time: %v", <-got)
		}
		clk.Advance(storeWait)
		if err := <-got; !errors.Is(err, errStoreSlow) {
			t.Fatalf("%v, want errStoreSlow", err)
		}
	})
}
