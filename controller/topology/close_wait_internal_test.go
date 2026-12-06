// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package topology

import (
	"testing"
	"time"
)

// TestServiceCloseWaitsForTheObserver: Close returns only after an
// observer being called has returned, and nothing is told after it
// (review #154).
func TestServiceCloseWaitsForTheObserver(t *testing.T) {
	h := newHarness(t, Config{}, router(1, 1024))
	entered, release := make(chan struct{}), make(chan struct{})
	called := 0
	h.svc.OnChanged(func(Topology) {
		called++
		close(entered)
		<-release
	})
	go h.svc.Snapshot()
	<-entered
	closed := make(chan struct{})
	go func() {
		h.svc.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Close returned while an observer was being called")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-closed
	h.set(router(1, 1024), router(2, 1025))
	h.svc.Snapshot()
	if called != 1 {
		t.Fatalf("the observer was called %d times, want 1 (none after Close)", called)
	}
}
