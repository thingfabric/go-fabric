// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestCommissioningGateLockFreeAfterEachStep: the cap, the reset, the
// mark and the drop each do what they say and return with the gate's
// lock free, and they complete while the Bridge's write lock is contended
// (the cap reads b.mu for the commissioning window, never under a read it
// already holds). The gate makes no host callbacks, so the lock is checked
// after each step rather than inside a callback.
func TestCommissioningGateLockFreeAfterEachStep(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	free := func(step string) {
		t.Helper()
		if !b.gate.lockFree() {
			t.Fatalf("the gate's lock is held after %s", step)
		}
	}
	underWriterPressure(t, b, func() {
		for i := range 20 {
			for range paseMaxErrors {
				b.recordFailedAttempt(context.Background(), attemptPASEPairing)
			}
			if !b.paseLockedOut() {
				t.Fatal("the cap did not lock PASE out")
			}
			free("the cap")
			b.resetPaseFailures()
			if b.paseLockedOut() {
				t.Fatal("a reset left PASE locked out")
			}
			free("the reset")
			id := datatype.SessionID(i + 1)
			if got := b.markPASECloses([]datatype.SessionID{id, id}); len(got) != 1 {
				t.Fatalf("markPASECloses marked %d, want 1", len(got))
			}
			if !b.paseCloseDeferred(id) {
				t.Fatal("the marked close is not deferred")
			}
			free("the mark")
			b.dropPASECloses()
			if b.paseCloseDeferred(id) || b.gate.deferredCount() != 0 {
				t.Fatal("a dropped close is still deferred")
			}
			free("the drop")
		}
	})
}
