// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	demdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// appliance is the real device behind a DemManager, which outlives the node.
type appliance struct {
	energy.NopDemManager
	paused atomic.Bool
}

func (a *appliance) Pause(context.Context, uint32, demdef.AdjustmentCauseEnum) error {
	a.paused.Store(true)
	return nil
}

func (a *appliance) PauseCompleted(context.Context) error { a.paused.Store(false); return nil }

func (a *appliance) CancelPause(context.Context, demdef.CauseEnum) error {
	a.paused.Store(false)
	return nil
}

func (a *appliance) build(t *testing.T) node.Endpoint {
	t.Helper()
	online, lo, hi := demdef.ESAStateOnline, int64(0), int64(7600000)
	kind := demdef.ESATypeEvse
	d, err := device.NewDeviceEnergyManagement(t.Context(), timedOptions(), demdef.Declare{
		Features:   demdef.FeaturePowerAdjustment | demdef.FeaturePausable | demdef.FeaturePowerForecastReporting,
		DemManager: a,
		Initial:    demdef.Patch{EsaType: &kind, EsaState: &online, AbsMinPower: &lo, AbsMaxPower: &hi},
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (r *energyRig) forecast() {
	r.t.Helper()
	yes, lo, hi, p := true, uint32(10), uint32(600), int64(1000)
	if err := r.dem().SetForecast(r.t.Context(), &demdef.ForecastStruct{
		StartTime: r.in(0), EndTime: r.in(time.Hour), IsPausable: true, ActiveSlotNumber: spec.ValueOf(uint16(0)),
		Slots: []demdef.SlotStruct{{
			MinDuration: 10, MaxDuration: 20, DefaultDuration: 15, SlotIsPausable: &yes, MinPauseDuration: &lo, MaxPauseDuration: &hi,
			NominalPower: &p, MinPower: &p, MaxPower: &p, NominalEnergy: &p,
		}},
	}); err != nil {
		r.t.Fatal(err)
	}
}

// TestDemPauseEnds: whatever becomes of the server, its node or its endpoint, the
// appliance does not stay paused, and a later start has nothing to end.
func TestDemPauseEnds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		refuses bool // the store takes the pause only later
		end     func(t *testing.T, r *energyRig)
	}{
		"a restart":                         {false, func(_ *testing.T, r *energyRig) { r.restart(time.Minute) }},
		"a restart after the store refused": {true, func(_ *testing.T, r *energyRig) { r.st.refuses.Store(false); r.restart(time.Minute) }},
		"a replacement":                     {false, func(_ *testing.T, r *energyRig) { r.replace(); r.clk.Advance(time.Hour) }},
		"a removed endpoint": {false, func(t *testing.T, r *energyRig) {
			t.Helper()
			if err := r.n.Aggregator().Remove(t.Context(), endpoint.StringKey(timedKey)); err != nil {
				t.Fatal(err)
			}
		}},
		"a factory reset": {false, func(t *testing.T, r *energyRig) {
			t.Helper()
			if err := r.n.FactoryReset(t.Context()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := &appliance{}
			r := newEnergyRig(t, a.build)
			r.forecast()
			r.st.refuses.Store(c.refuses)
			r.invoke(r.dem(), demdef.CmdPauseRequest, demdef.PauseRequestRequest{Duration: 60, Cause: demdef.AdjustmentCauseLocalOptimization})
			if !a.paused.Load() {
				t.Fatal("the appliance is not paused")
			}
			c.end(t, r)
			r.until("the appliance to resume", func() bool { return !a.paused.Load() })
			r.until("the session to be dropped", func() bool {
				v, _, err := r.st.GetSetting(t.Context(), store.Setting("nonvolatile."+timedKey+".0098.session"))
				return err == nil && v == ""
			})
		})
	}
}

// TestDemOptOutSurvives: the user's opt-out outlives a replacement and a restart.
func TestDemOptOutSurvives(t *testing.T) {
	t.Parallel()
	a := &appliance{}
	r := newEnergyRig(t, a.build)
	if err := r.dem().SetOptOutState(t.Context(), demdef.OptOutStateOptOut); err != nil {
		t.Fatal(err)
	}
	r.replace()
	if got := r.dem().OptOutState(); got != demdef.OptOutStateOptOut {
		t.Errorf("OptOutState %v after the replacement", got)
	}
	r.restart(0)
	if got := r.dem().OptOutState(); got != demdef.OptOutStateOptOut {
		t.Errorf("OptOutState %v after the restart", got)
	}
}
