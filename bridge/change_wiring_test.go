// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync/atomic"
	"testing"
)

// TestChangeWiringHostCallbacksOutsideTheLocks: the host's unsubscribe
// closures run with no lock of the Bridge or of the wiring held — one
// that re-enters the Bridge for writing completes — and rewiring and both
// detaches complete while the Bridge's write lock is contended.
func TestChangeWiringHostCallbacksOutsideTheLocks(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	var ran atomic.Int32
	reenter := func() {
		if !b.wiring.lockFree() {
			t.Error("unsubscriber called with the wiring's lock held")
		}
		b.mu.Lock() // a host unsubscribe that re-enters the bridge
		ran.Add(1)
		b.mu.Unlock()
	}
	seed := func(switches bool) {
		b.mu.Lock()
		b.wiring.setMeasurementUnsubscribers([]func(){reenter})
		if switches {
			hooks := b.wiring.newSwitchHooks()
			hooks.unsubs = []func(){reenter}
			b.wiring.serveSwitchHooks(hooks)
		}
		b.mu.Unlock()
	}
	underWriterPressure(t, b, func() {
		seed(false)
		generation := b.rewireMeasurementListeners()
		seed(false)
		b.detachListenersOfGeneration(generation)
		seed(true)
		b.detachHostListeners()
	})
	if got := ran.Load(); got != 4 {
		t.Fatalf("%d unsubscribers ran, want 4", got)
	}
}
