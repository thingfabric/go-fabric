// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	whm "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// reentry runs the next call it is given once, synchronously, from inside
// what it is told of — an attribute change ([reentry.observe]) or an event
// (as the server's event emitter, the bridge's inline SetOnEvent hook) —
// the module's contract: an observer may call the server back
// (specserver.AroundStore, server.go).
type reentry struct {
	mu   sync.Mutex
	next func(ctx context.Context) error
	err  error
	ran  bool
}

func (r *reentry) fire(ctx context.Context) {
	r.mu.Lock()
	fn := r.next
	r.next = nil
	r.mu.Unlock()
	if fn == nil {
		return
	}
	err := fn(ctx)
	r.mu.Lock()
	r.err, r.ran = err, true
	r.mu.Unlock()
}

func observe(srv contract.AttributeChangeNotifier) *reentry {
	r := &reentry{}
	srv.OnAttributeChange(func(ctx context.Context, _ contract.Change) { r.fire(ctx) })
	return r
}

// MatterEmitEvent implements [contract.EventEmitter]: an event hook.
func (r *reentry) MatterEmitEvent(ctx context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, _ any, _ contract.EventPriority) {
	r.fire(ctx)
}

// run arms back, runs call and fails when call does not return within
// go test's -timeout — a lock held across the telling deadlocks it — or when
// back did not run or failed.
func (r *reentry) run(t *testing.T, what string, back func(ctx context.Context) error, call func() error) {
	t.Helper()
	r.mu.Lock()
	r.next, r.err, r.ran = back, nil, false
	r.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- call() }()
	// No wall-clock guard (clock.TestSleepRatchet): a deadlock leaves this
	// receive blocked until go test's -timeout, whose goroutine dump names
	// the lock held across the telling.
	if err := <-done; err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ran || r.err != nil {
		t.Fatalf("%s: the observer's call ran %v, err %v", what, r.ran, r.err)
	}
}

// hooked mounts srv with r as its event emitter.
func hooked(srv interface {
	SetMatterEventEmitter(contract.EventEmitter)
	SetEndpoint(datatype.EndpointNumber)
},
) *reentry {
	r := &reentry{}
	srv.SetMatterEventEmitter(r)
	srv.SetEndpoint(2)
	return r
}

// TestCommodityMeteringObserverCallsBack: an observer of a setter that
// stores under the server's mutex calls another such setter.
func TestCommodityMeteringObserverCallsBack(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewCommodityMetering(energy.CommodityMeteringConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	r := observe(srv)
	ctx := context.Background()
	r.run(t, "SetMaximumMeteredQuantities", func(ctx context.Context) error {
		return srv.SetMeteredQuantity(ctx, []commtr.MeteredQuantityStruct{{TariffComponentIds: []uint32{1}, Quantity: 5}})
	}, func() error { return srv.SetMaximumMeteredQuantities(ctx, ptrTo(uint16(2))) })
	r.run(t, "SetAttributes", func(ctx context.Context) error {
		return srv.SetMaximumMeteredQuantities(ctx, ptrTo(uint16(3)))
	}, func() error { return srv.Set(ctx, commtr.AttrMeteredQuantity, nil) })
	if got := srv.MaximumMeteredQuantities(); got == nil || *got != 3 {
		t.Fatalf("MaximumMeteredQuantities %v, want the observer's 3", got)
	}
}

// TestEvseObserverCallsBack: an observer of a state-machine change, and an
// event hook of one of its events, call a host setter that takes the state
// lock.
func TestEvseObserverCallsBack(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewEnergyEvse(energy.EvseConfig{Version: versiontest.Profile(), Features: evse.FeatureChargingPreferences, UserMaximumChargeCurrent: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	hook := hooked(srv)
	r := observe(srv)
	basicFunctionality(t, srv)
	ctx := context.Background()
	r.run(t, "SetHardwareState, attribute", func(ctx context.Context) error {
		return srv.SetUserMaximumChargeCurrent(ctx, 16000)
	}, func() error { return srv.SetHardwareState(ctx, evse.StatePluggedInNoDemand) })
	if got := srv.UserMaximumChargeCurrent(); got != 16000 {
		t.Fatalf("UserMaximumChargeCurrent %d, want the observer's 16000", got)
	}
	hook.run(t, "SetHardwareState, event", func(ctx context.Context) error {
		return srv.SetUserMaximumChargeCurrent(ctx, 20000)
	}, func() error { return srv.SetHardwareState(ctx, evse.StateNotPluggedIn) })
	if got := srv.UserMaximumChargeCurrent(); got != 20000 {
		t.Fatalf("UserMaximumChargeCurrent %d, want the hook's 20000", got)
	}
}

// TestWaterHeaterObserverCallsBack: an observer of a Boost's BoostState
// invokes CancelBoost, which takes the command queue the Boost held, and a
// hook of BoostStarted ends the boost through the host.
func TestWaterHeaterObserverCallsBack(t *testing.T) {
	t.Parallel()
	srv := newWaterHeater(t, 0, &booster{})
	hook := hooked(srv)
	r := observe(srv)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	boost := func() error {
		_, err := srv.MatterInvoke(ctx, whm.CmdBoost, whm.BoostRequest{BoostInfo: whm.WaterHeaterBoostInfoStruct{Duration: 60}})
		return err
	}
	r.run(t, "Boost, attribute", func(ctx context.Context) error {
		_, err := srv.MatterInvoke(ctx, whm.CmdCancelBoost, whm.CancelBoostRequest{})
		return err
	}, boost)
	if st := srv.BoostState(); st != whm.BoostStateInactive {
		t.Fatalf("BoostState %v, want the observer's cancel", st)
	}
	hook.run(t, "Boost, event", func(ctx context.Context) error { return srv.EndBoost(ctx) }, boost)
	if st := srv.BoostState(); st != whm.BoostStateInactive {
		t.Fatalf("BoostState %v, want the hook's end", st)
	}
}

// TestCommodityPriceObserverCallsBack: an observer of SetCurrentPrice's
// store, and a hook of its PriceChange, call a setter that takes the
// server's mutex.
func TestCommodityPriceObserverCallsBack(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewCommodityPrice(energy.CommodityPriceConfig{Version: versiontest.Profile(), Features: cp.FeatureForecasting})
	if err != nil {
		t.Fatal(err)
	}
	hook := hooked(srv)
	r := observe(srv)
	ctx := context.Background()
	price := triggerPrice(100)
	r.run(t, "SetCurrentPrice, attribute", func(ctx context.Context) error {
		return srv.SetForecast(ctx, []cp.CommodityPriceStruct{price})
	}, func() error { return srv.SetCurrentPrice(ctx, &price) })
	hook.run(t, "SetCurrentPrice, event", func(ctx context.Context) error {
		return srv.SetCurrentPrice(ctx, &price)
	}, func() error { return srv.SetCurrentPrice(ctx, nil) })
	if got := srv.CurrentPrice(); got == nil {
		t.Fatal("CurrentPrice null, want the hook's price")
	}
}

// TestGridConditionsObserverCallsBack: an observer of
// SetCurrentConditions' store, and a hook of CurrentConditionsChanged,
// call back into the server.
func TestGridConditionsObserverCallsBack(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewElectricalGridConditions(energy.GridConditionsConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	hook := hooked(srv)
	r := observe(srv)
	ctx := context.Background()
	cond := egc.ElectricalGridConditionsStruct{
		PeriodStart: 100, PeriodEnd: spec.ValueOf(uint32(1900)),
		GridCarbonIntensity: 230, GridCarbonLevel: egc.ThreeLevelMedium, LocalCarbonLevel: egc.ThreeLevelLow,
	}
	r.run(t, "SetCurrentConditions, attribute", func(ctx context.Context) error {
		return srv.SetLocalGenerationAvailable(ctx, ptrTo(true))
	}, func() error { return srv.SetCurrentConditions(ctx, &cond) })
	hook.run(t, "SetCurrentConditions, event", func(ctx context.Context) error {
		return srv.SetCurrentConditions(ctx, &cond)
	}, func() error { return srv.SetCurrentConditions(ctx, nil) })
	if v := read(t, srv, egc.AttrCurrentConditions); v == nil {
		t.Fatal("CurrentConditions null, want the hook's")
	}
}

// TestDEMObserverCallsBack: an observer of a host setter's store, and a
// hook of PowerAdjustStart, call a DeviceEnergyManagement setter that
// takes the state lock.
func TestDEMObserverCallsBack(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewDeviceEnergyManagement(energy.DeviceEnergyConfig{
		Version:  versiontest.Profile(),
		Features: dem.FeaturePowerAdjustment, EsaType: dem.ESATypeEvse, EsaState: dem.ESAStateOnline,
		AbsMinPower: 1200000, AbsMaxPower: 7600000, Manager: energy.NopDemManager{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closing(srv))
	hook := hooked(srv)
	r := observe(srv)
	ctx := context.Background()
	if err := srv.SetPowerAdjustmentCapability(ctx, triggerCapability()); err != nil {
		t.Fatal(err)
	}
	r.run(t, "SetEsaState, attribute", func(ctx context.Context) error {
		return srv.SetAbsMinPower(ctx, 1300000)
	}, func() error { return srv.SetEsaState(ctx, dem.ESAStateOffline) })
	if got := srv.AbsMinPower(); got != 1300000 {
		t.Fatalf("AbsMinPower %d, want the observer's 1300000", got)
	}
	r.run(t, "SetEsaState back, attribute", func(ctx context.Context) error {
		return srv.SetPowerAdjustmentCapability(ctx, triggerCapability())
	}, func() error { return srv.SetEsaState(ctx, dem.ESAStateOnline) })
	hook.run(t, "PowerAdjustRequest, event", func(ctx context.Context) error {
		return srv.SetAbsMaxPower(ctx, 7700000)
	}, func() error {
		return demInvoke(srv, dem.CmdPowerAdjustRequest, dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization})
	})
	if got := srv.AbsMaxPower(); got != 7700000 {
		t.Fatalf("AbsMaxPower %d, want the hook's 7700000", got)
	}
}

// TestCommodityTariffObserverCallsBack: an observer of UpdateTariff's and
// SyncTime's stores calls ClearTariff and SyncTime, which take the
// server's mutex (commoditytariff's nil-Tx stores).
func TestCommodityTariffObserverCallsBack(t *testing.T) {
	t.Parallel()
	srv, _ := newTariff(t)
	r := observe(srv)
	ctx := context.Background()
	r.run(t, "UpdateTariff, attribute", func(ctx context.Context) error {
		return srv.SyncTime(ctx)
	}, func() error { return srv.UpdateTariff(ctx, sample2()) })
	r.run(t, "SyncTime, attribute", func(ctx context.Context) error {
		return srv.SyncTime(ctx)
	}, func() error { return srv.ClearTariff(ctx) })
}
