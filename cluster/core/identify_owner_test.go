// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
)

// TestIdentify_CloseWaitsForTheCountdown pins Identify as the owner of
// its countdown goroutine (ADR 0026 principle 5): Close returns after the
// goroutine did — its ticker is stopped, nothing stays armed on the
// clock.
func TestIdentify_CloseWaitsForTheCountdown(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC))
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile(), Clock: clk}))
	if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, uint16(600)); err != nil {
		t.Fatalf("MatterInvoke(Identify): %v", err)
	}
	for range 10_000 { // the countdown arms its ticker on its own goroutine
		if clk.Pending() > 0 {
			break
		}
		clk.Yield()
	}
	if clk.Pending() != 1 {
		t.Fatalf("%d timers armed, want the countdown's ticker", clk.Pending())
	}
	id.Close()
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d timers armed after Close, want 0 — the countdown still runs", n)
	}
}
