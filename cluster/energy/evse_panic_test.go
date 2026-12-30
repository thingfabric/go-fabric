// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
)

// TestAnEnabledSupplyEndsAfterAPanicOfTheTime: a host's Matter time that
// panics when ChargingEnabledUntil passed leaves the check to the next
// one, 30 s later, which disables the supply.
func TestAnEnabledSupplyEndsAfterAPanicOfTheTime(t *testing.T) {
	t.Parallel()
	b := newEvseBench(t)
	var fails atomic.Bool
	b.srv.AttachMatterTime(func() (uint32, bool) {
		if fails.Load() {
			panic("the host's clock")
		}
		return demEpoch(b.clk.Now()), true
	})
	b.ok(demInvoke(b.srv, evse.CmdEnableCharging, evse.EnableChargingRequest{ChargingEnabledUntil: spec.ValueOf(*b.in(time.Hour)), MinimumChargeCurrent: 6000, MaximumChargeCurrent: 10000}))
	fails.Store(true)
	b.clk.Advance(time.Hour + time.Second)
	if got := b.srv.SupplyState(); got != evse.SupplyStateChargingEnabled {
		t.Fatalf("SupplyState %d with a clock that panics, want ChargingEnabled still", got)
	}
	fails.Store(false)
	b.clk.Advance(30 * time.Second)
	if got := b.srv.SupplyState(); got != evse.SupplyStateDisabled {
		t.Fatalf("SupplyState %d after the next check, want Disabled", got)
	}
}
