// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package energy_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	ct "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	ep "thingfabric.dev/go-fabric/cluster/spec/energypreference"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	whm "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestWaterHeaterManagementOrigins is the origin audit of the
// WaterHeaterManagement server: the device's own TankPercentage is
// OriginHostSet, a Boost OriginCommand, a controller's write of the
// read-only BoostState nothing.
func TestWaterHeaterManagementOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()

		return newWaterHeater(t, whm.FeatureTankPercent, &booster{})
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if err := wrapseam.Wrap[whm.Server](srv).Set(context.Background(), whm.Patch{TankPercentage: typedPtr(uint8(80))}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			req := whm.BoostRequest{BoostInfo: whm.WaterHeaterBoostInfoStruct{Duration: 600, OneShot: typedPtr(true)}}
			if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), whm.CmdBoost, req); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), whm.AttrBoostState, uint8(1)); err == nil {
				tb.Fatal("a write of the read-only BoostState succeeded")
			}
		}},
	)
}

// TestCommodityTariffOrigins is the origin audit of the CommodityTariff
// server: the host's tariff (a typed Set of the tariff attributes) is
// OriginHostSet, a controller's write of the read-only TariffUnit
// nothing. No command row: GetTariffComponent and GetDayEntry only read.
func TestCommodityTariffOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()

		srv, _ := newTariff(t)
		return srv
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			tariff := sample2()
			err := wrapseam.Wrap[ct.Server](srv).Set(context.Background(), ct.Patch{
				TariffInfo:                 new(spec.NullableOf(tariff.TariffInfo)),
				TariffUnit:                 new(spec.NullableOf(tariff.TariffUnit)),
				StartDate:                  new(spec.NullableOf(tariff.StartDate)),
				DefaultRandomizationOffset: new(spec.NullableOf(tariff.DefaultRandomizationOffset)),
				DefaultRandomizationType:   new(spec.NullableOf(tariff.DefaultRandomizationType)),
				DayEntries:                 new(spec.ValueOf(tariff.DayEntries)),
				DayPatterns:                new(spec.ValueOf(tariff.DayPatterns)),
				TariffComponents:           new(spec.ValueOf(tariff.TariffComponents)),
				TariffPeriods:              new(spec.ValueOf(tariff.TariffPeriods)),
				IndividualDays:             new(spec.ValueOf(tariff.IndividualDays)),
				CalendarPeriods:            new(spec.ValueOf(tariff.CalendarPeriods)),
			})
			if err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), ct.AttrTariffUnit, uint8(1)); err == nil {
				tb.Fatal("a write of the read-only TariffUnit succeeded")
			}
		}},
	)
}

// TestDeviceEnergyManagementOrigins is the origin audit of the
// DeviceEnergyManagement server: the device's own AbsMaxPower is
// OriginHostSet, a PowerAdjustRequest OriginCommand, a controller's write
// of the read-only EsaState nothing.
func TestDeviceEnergyManagementOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()

		srv, _ := newDEM(t, demPFRSet, &demHost{})
		if err := srv.SetPowerAdjustmentCapability(context.Background(), triggerCapability()); err != nil {
			tb.Fatal(err)
		}
		return srv
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if err := wrapseam.Wrap[dem.Server](srv).Set(context.Background(), dem.Patch{AbsMaxPower: typedPtr(int64(9000000))}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			req := dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization}
			if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), dem.CmdPowerAdjustRequest, req); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), dem.AttrEsaState, uint8(0)); err == nil {
				tb.Fatal("a write of the read-only EsaState succeeded")
			}
		}},
	)
}

// TestEnergyPreferenceOrigins is the origin audit of the EnergyPreference
// server: the device's own CurrentEnergyBalance is OriginHostSet, a
// controller's write of it OriginControllerWrite. No command row: the
// cluster defines none.
func TestEnergyPreferenceOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()

		srv, err := energy.NewEnergyPreference(preferenceConfig(ep.FeatureEnergyBalance))
		if err != nil {
			tb.Fatal(err)
		}
		return srv
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if err := wrapseam.Wrap[ep.Server](srv).Set(context.Background(), ep.Patch{CurrentEnergyBalance: typedPtr(uint8(1))}); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.Write(ep.AttrCurrentEnergyBalance, uint8(2)),
	)
}

// TestEvseOrigins is the origin audit of the EnergyEvse server's
// UserMaximumChargeCurrent write: the charge limit the write moves
// (EnergyEvseDelegateImpl.cpp:1828-1836, ComputeMaxChargeCurrentLimit) is
// the write's consequence and reaches the listeners from
// OriginControllerWrite with the written attribute; a host's circuit
// capacity moves it from OriginHostSet.
func TestEvseOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()
		srv, _, _ := newEvse(t, evse.FeatureChargingPreferences)
		basicFunctionality(t, srv)
		pluggedIn(t, srv)
		enableCharging(t, srv, nil, 6000, 12000)
		return srv
	},
		spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Attributes: []datatype.AttributeID{evse.AttrMaximumChargeCurrent}, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if err := srv.(*energy.EvseServer).SetCircuitCapacity(context.Background(), 10000); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "controller write", Want: contract.OriginControllerWrite, Attributes: []datatype.AttributeID{evse.AttrUserMaximumChargeCurrent, evse.AttrMaximumChargeCurrent}, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			ctx := contract.WithOrigin(context.Background(), contract.OriginControllerWrite)
			if _, err := srv.MatterWrite(ctx, evse.AttrUserMaximumChargeCurrent, int64(6000)); err != nil {
				tb.Fatal(err)
			}
		}},
	)
}

// TestDeviceEnergyManagementOriginUnderConcurrency: the origin is a
// parameter of every change, not a server-wide state a command stamps.
// A host set running beside commands reports OriginHostSet, and the
// commands' EsaState changes OriginCommand. Run with -race.
func TestDeviceEnergyManagementOriginUnderConcurrency(t *testing.T) {
	t.Parallel()
	srv, _ := newDEM(t, demPFRSet, &demHost{})
	if err := srv.SetPowerAdjustmentCapability(context.Background(), triggerCapability()); err != nil {
		t.Fatal(err)
	}
	var (
		mu   sync.Mutex
		errs []string
	)
	unsubscribe := srv.OnAttributeChange(func(_ context.Context, ch contract.Change) {
		var want contract.Origin
		switch {
		case slices.Contains(ch.Attributes, dem.AttrAbsMaxPower):
			want = contract.OriginHostSet
		case slices.Contains(ch.Attributes, dem.AttrEsaState):
			want = contract.OriginCommand
		default:
			return
		}
		if ch.Origin != want {
			mu.Lock()
			errs = append(errs, fmt.Sprintf("change %v from %v, want %v", ch.Attributes, ch.Origin, want))
			mu.Unlock()
		}
	})
	defer unsubscribe()
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 200 {
			if err := srv.SetAbsMaxPower(context.Background(), int64(7600000+i+1)); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wg.Go(func() {
		req := dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization}
		for range 100 {
			if err := demInvoke(srv, dem.CmdPowerAdjustRequest, req); err != nil {
				t.Error(err)
				return
			}
			if err := demInvoke(srv, dem.CmdCancelPowerAdjustRequest, nil); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	for _, e := range errs {
		t.Error(e)
	}
}
