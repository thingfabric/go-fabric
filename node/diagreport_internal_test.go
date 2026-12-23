// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// TestAddressAfterTheAttemptLeavesItsReport: the check for an address after a
// join runs beside the attempt and can find one once the attempt's report is
// cut. The report shares the attempt's timeline and is encoded without the
// recorder's lock, so nothing is written to it any more; an attempt that
// still runs notes the address.
func TestAddressAfterTheAttemptLeavesItsReport(t *testing.T) {
	t.Parallel()
	n, err := New(t.Context(), startupTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	rec := n.pairRec
	begin := func() *attemptRec {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		a := rec.beginLocked(pairsignal.Event{At: rec.clk.Now(), Transport: "ble"})
		a.handover = &diagreport.Handover{Shape: "concurrent"}
		return a
	}
	end := func() {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.finishLocked()
	}

	running := begin()
	rec.addressed(running)
	if running.handover.AddressAt.IsZero() {
		t.Error("the running attempt did not note the address")
	}
	end()

	ended := begin()
	end()
	rec.addressed(ended)
	if !ended.handover.AddressAt.IsZero() {
		t.Error("the address was written into the timeline of a report already cut")
	}
	rec.queue.settle(t.Context())
}
