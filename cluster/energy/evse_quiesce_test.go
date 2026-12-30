// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"testing"
	"time"

	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/contract"
)

// TestEvseMatterCloseStopsTheEnabledTimer: the bridge quiesces a server
// that leaves the topology through contract.Lifecycle
// (bridge.reconcileQuiescers). Afterwards the enabled-until timer is not
// armed — neither the deadline timer nor the 30-s re-check a node without
// a time re-arms for ever — and advancing the clock past the deadline
// leaves the supply enabled, tells the host nothing and emits no event.
func TestEvseMatterCloseStopsTheEnabledTimer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		synced bool
	}{
		{"deadline", true},
		{"no time, the 30-s re-check", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Unix(1700000000, 0))
			host := &evseHost{}
			srv, err := energy.NewEnergyEvse(energy.EvseConfig{
				Version:  versiontest.Profile(),
				Features: evse.FeatureChargingPreferences, UserMaximumChargeCurrent: true,
				RandomizationDelayWindow: true, ApproximateEvEfficiency: true, StartDiagnostics: true,
				Host: host, Clock: clk,
			})
			if err != nil {
				t.Fatal(err)
			}
			host.srv = srv
			ev := &energyEvents{}
			srv.SetMatterEventEmitter(ev)
			srv.SetEndpoint(2)
			t.Cleanup(srv.Close)
			basicFunctionality(t, srv)
			pluggedIn(t, srv)
			until := demEpoch(clk.Now()) + 60
			if !tc.synced {
				srv.AttachMatterTime(func() (uint32, bool) { return 0, false })
			}
			enableCharging(t, srv, &until, 6000, 60000)
			wantEvse(t, "enabled", srv, evse.StatePluggedInNoDemand, evse.SupplyStateChargingEnabled)
			if n := clk.Pending(); n != 1 {
				t.Fatalf("%d timers armed, want the enabled-until timer", n)
			}
			ev.take()
			host.mu.Lock()
			host.changes = nil
			host.mu.Unlock()

			q, ok := any(srv).(contract.Lifecycle)
			if !ok {
				t.Fatal("EvseServer is not a contract.Lifecycle: the bridge cannot stop its enabled-until timer")
			}
			_ = q.MatterClose(context.Background())
			if n := clk.Pending(); n != 0 {
				t.Fatalf("%d timers armed after MatterClose, want 0", n)
			}
			if !tc.synced {
				// The time arrives later: nothing may act on the old deadline.
				srv.AttachMatterTime(func() (uint32, bool) { return demEpoch(clk.Now()), true })
			}
			clk.Advance(5 * time.Minute)
			wantEvse(t, "after MatterClose", srv, evse.StatePluggedInNoDemand, evse.SupplyStateChargingEnabled)
			if evs := ev.take(); len(evs) != 0 {
				t.Errorf("events %+v after MatterClose", evs)
			}
			host.mu.Lock()
			defer host.mu.Unlock()
			if len(host.changes) != 0 {
				t.Errorf("host told %+v after MatterClose", host.changes)
			}
		})
	}
}

// TestEvseReAddedAfterMatterCloseEnforcesTheDeadline: a reassembly drops
// the server (MatterClose) and a later one puts the same object back,
// stamping its endpoint (bridge.Reassemble → SetEndpoint) as
// node.Aggregator's Remove and Add of the same Endpoint do. The
// enabled-until deadline the controller set before is enforced again: a
// deadline still ahead re-arms the timer, one that passed while the server
// was out disables at once.
func TestEvseReAddedAfterMatterCloseEnforcesTheDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		out  time.Duration // how long the server is out of the topology
	}{
		{"deadline ahead", 10 * time.Second},
		{"deadline passed while out", 2 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Unix(1700000000, 0))
			host := &evseHost{}
			srv, err := energy.NewEnergyEvse(energy.EvseConfig{
				Version:  versiontest.Profile(),
				Features: evse.FeatureChargingPreferences, UserMaximumChargeCurrent: true,
				RandomizationDelayWindow: true, ApproximateEvEfficiency: true, StartDiagnostics: true,
				Host: host, Clock: clk,
			})
			if err != nil {
				t.Fatal(err)
			}
			host.srv = srv
			ev := &energyEvents{}
			srv.SetMatterEventEmitter(ev)
			srv.SetEndpoint(2)
			t.Cleanup(srv.Close)
			basicFunctionality(t, srv)
			pluggedIn(t, srv)
			until := demEpoch(clk.Now()) + 60
			enableCharging(t, srv, &until, 6000, 60000)

			_ = srv.MatterClose(context.Background())
			clk.Advance(tc.out)
			if got := srv.SupplyState(); got != evse.SupplyStateChargingEnabled {
				t.Fatalf("SupplyState %v while out of the topology; want it untouched", got)
			}
			srv.SetMatterEventEmitter(ev) // the later reassembly
			srv.SetEndpoint(2)
			clk.Advance(5 * time.Minute)
			wantEvse(t, "past the deadline after the re-add", srv, evse.StatePluggedInNoDemand, evse.SupplyStateDisabled)
		})
	}
}
