// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestCommissioningGatePathsUnderWriterPressure: the lockout and the PASE
// close paths take the gate's lock alone, never across a call — each
// leaves it free — and complete while the Bridge's write lock is
// contended.
func TestCommissioningGatePathsUnderWriterPressure(t *testing.T) {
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
				b.recordFailedAttempt(attemptPASEPairing)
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
