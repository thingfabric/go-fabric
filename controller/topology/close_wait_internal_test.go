// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package topology

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
)

// TestServiceCloseWaitsForTheObserver: Close returns only after an
// observer being called has returned, and nothing is told after it
// (review #154).
func TestServiceCloseWaitsForTheObserver(t *testing.T) {
	h := newHarness(t, Config{}, router(1, 1024))
	entered, release := make(chan struct{}), make(chan struct{})
	var finished atomic.Bool
	called := 0
	h.svc.OnChanged(func(context.Context, Topology) {
		called++
		close(entered)
		<-release
		finished.Store(true)
	})
	go h.svc.Snapshot()
	<-entered
	closed := make(chan bool)
	go func() {
		h.svc.Close()
		closed <- finished.Load()
	}()
	// Give Close the chance to return early; a Close that waits returns
	// only after the observer finished.
	for range 100 {
		runtime.Gosched()
	}
	close(release)
	if !<-closed {
		t.Fatal("Close returned while an observer was being called")
	}
	h.set(router(1, 1024), router(2, 1025))
	h.svc.Snapshot()
	if called != 1 {
		t.Fatalf("the observer was called %d times, want 1 (none after Close)", called)
	}
}
