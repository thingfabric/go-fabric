// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	hostpanic "thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiontest"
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

// brokenMeter is an evseHost whose meter panics while broken is set.
type brokenMeter struct {
	*evseHost
	broken atomic.Bool
}

func (h *brokenMeter) EvseEnergyMeter(ctx context.Context, discharging bool) int64 {
	if h.broken.Load() {
		panic("the meter is broken")
	}
	return h.evseHost.EvseEnergyMeter(ctx, discharging)
}

// TestAChargeBeginsThoughTheMeterPanics: the meter is read while the state changes. Its
// panic reaches the caller once the change is whole: the vehicle charges, the event is
// out, and the next change finds the server free.
func TestAChargeBeginsThoughTheMeterPanics(t *testing.T) {
	t.Parallel()
	host := &brokenMeter{evseHost: &evseHost{}}
	srv, err := energy.NewEnergyEvse(energy.EvseConfig{Version: versiontest.Profile(), Features: evse.FeatureChargingPreferences, UserMaximumChargeCurrent: true, Host: host})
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
	enableCharging(t, srv, nil, 6000, 32000)
	ev.take()
	host.broken.Store(true)
	if err := hostpanic.Caught(func() error { return srv.SetHardwareState(t.Context(), evse.StatePluggedInDemand) }); !hostpanic.Panicked(err) {
		t.Errorf("the change answered %v, want the meter's panic", err)
	}
	wantEvse(t, "demand", srv, evse.StatePluggedInCharging, evse.SupplyStateChargingEnabled)
	if evs := ev.take(); len(evs) != 1 || evs[0].id != evse.EventEnergyTransferStarted {
		t.Errorf("events %+v, want EnergyTransferStarted", evs)
	}
	host.broken.Store(false)
	if err := srv.SetHardwareState(t.Context(), evse.StatePluggedInNoDemand); err != nil {
		t.Fatal(err)
	}
	wantEvse(t, "no demand", srv, evse.StatePluggedInNoDemand, evse.SupplyStateChargingEnabled)
}

// TestATransferOfAnUnknownMeterCountsNoEnergy: a meter that panicked at the start of a
// transfer leaves nothing to count from, so its stop reports 0; the next transfer, which
// the meter was read for, reports what it moved.
func TestATransferOfAnUnknownMeterCountsNoEnergy(t *testing.T) {
	t.Parallel()
	host := &steppedMeter{evseHost: &evseHost{}}
	host.reading.Store(5_000_000)
	srv, err := energy.NewEnergyEvse(energy.EvseConfig{Version: versiontest.Profile(), Features: evse.FeatureChargingPreferences, UserMaximumChargeCurrent: true, Host: host})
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
	enableCharging(t, srv, nil, 6000, 32000)
	for _, tc := range []struct {
		broken bool
		want   int64
	}{{true, 0}, {false, 1000}} {
		ev.take()
		host.broken.Store(tc.broken)
		if err := hostpanic.Caught(func() error { return srv.SetHardwareState(t.Context(), evse.StatePluggedInDemand) }); hostpanic.Panicked(err) != tc.broken {
			t.Errorf("the start answered %v", err)
		}
		host.broken.Store(false)
		host.reading.Add(1000)
		if err := srv.SetHardwareState(t.Context(), evse.StatePluggedInNoDemand); err != nil {
			t.Fatal(err)
		}
		evs := ev.take()
		stopped, ok := evs[len(evs)-1].data.(evse.EnergyTransferStoppedEvent)
		if !ok || stopped.EnergyTransferred != tc.want {
			t.Errorf("the last event of %+v, want EnergyTransferStopped with %d", evs, tc.want)
		}
	}
}

// steppedMeter is an evseHost whose meter reads reading and panics while broken is set.
type steppedMeter struct {
	*evseHost
	broken  atomic.Bool
	reading atomic.Int64
}

func (h *steppedMeter) EvseEnergyMeter(context.Context, bool) int64 {
	if h.broken.Load() {
		panic("the meter is broken")
	}
	return h.reading.Load()
}
