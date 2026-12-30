// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	evsedef "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	ep "thingfabric.dev/go-fabric/cluster/spec/energypreference"
	whm "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetIsOneCommit: one host SetAttributes that changes several
// attributes of an energy server is one commit — the change listeners
// hear one Change.
func TestSetIsOneCommit(t *testing.T) {
	t.Parallel()
	t.Run("CommodityPrice", func(t *testing.T) {
		t.Parallel()
		srv, err := energy.NewCommodityPrice(energy.CommodityPriceConfig{Version: versiontest.Profile(), Features: cp.FeatureForecasting})
		if err != nil {
			t.Fatal(err)
		}
		paritytest.SetIsOneCommit(t, "*energy.CommodityPriceServer", srv, map[datatype.AttributeID]any{
			cp.AttrTariffUnit: uint8(cp.TariffUnitKVAh),
			cp.AttrCurrency:   &cp.Currency{Currency: 978, DecimalPoints: 2},
		})
	})
	t.Run("ElectricalGridConditions", func(t *testing.T) {
		t.Parallel()
		srv, err := energy.NewElectricalGridConditions(energy.GridConditionsConfig{Version: versiontest.Profile(), Features: egc.FeatureForecasting})
		if err != nil {
			t.Fatal(err)
		}
		paritytest.SetIsOneCommit(t, "*energy.GridConditionsServer", srv, map[datatype.AttributeID]any{
			egc.AttrLocalGenerationAvailable: true,
			egc.AttrForecastConditions: []egc.ElectricalGridConditionsStruct{
				{PeriodStart: 1, PeriodEnd: spec.ValueOf(uint32(2)), GridCarbonLevel: egc.ThreeLevelLow},
			},
		})
	})
	t.Run("CommodityMetering", func(t *testing.T) {
		t.Parallel()
		srv, err := energy.NewCommodityMetering(energy.CommodityMeteringConfig{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		paritytest.SetIsOneCommit(t, "*energy.CommodityMeteringServer", srv, map[datatype.AttributeID]any{
			commtr.AttrMaximumMeteredQuantities: uint16(2),
			commtr.AttrTariffUnit:               uint8(1),
		})
	})
	t.Run("CommodityTariff", func(t *testing.T) {
		t.Parallel()
		srv, _ := newTariff(t)
		paritytest.SetIsOneCommit(t, "*energy.CommodityTariffServer", srv, tariffValues(t, sample2()))
	})
	t.Run("DeviceEnergyManagement", func(t *testing.T) {
		t.Parallel()
		srv, _ := newDEM(t, demPFRSet, &demHost{})
		paritytest.SetIsOneCommit(t, "*energy.DeviceEnergyManagementServer", srv, map[datatype.AttributeID]any{
			dem.AttrEsaState:    uint8(dem.ESAStateOffline),
			dem.AttrAbsMaxPower: int64(8000000),
			dem.AttrOptOutState: uint8(dem.OptOutStateLocalOptOut),
		})
	})
	t.Run("EnergyEvse", func(t *testing.T) {
		t.Parallel()
		srv, _, _ := newEvse(t, evsedef.FeatureChargingPreferences|evsedef.FeatureSoCReporting|evsedef.FeaturePlugAndCharge)
		paritytest.SetIsOneCommit(t, "*energy.EvseServer", srv, map[datatype.AttributeID]any{
			evsedef.AttrUserMaximumChargeCurrent: int64(10000),
			evsedef.AttrVehicleId:                "VIN-1",
		})
	})
	t.Run("EnergyPreference", func(t *testing.T) {
		t.Parallel()
		srv, err := energy.NewEnergyPreference(preferenceConfig(ep.FeatureEnergyBalance | ep.FeatureLowPowerModeSensitivity))
		if err != nil {
			t.Fatal(err)
		}
		paritytest.SetIsOneCommit(t, "*energy.PreferenceServer", srv, map[datatype.AttributeID]any{
			ep.AttrCurrentEnergyBalance:           uint8(2),
			ep.AttrCurrentLowPowerModeSensitivity: uint8(1),
		})
	})
	t.Run("WaterHeaterManagement", func(t *testing.T) {
		t.Parallel()
		srv := newWaterHeater(t, whm.FeatureEnergyManagement|whm.FeatureTankPercent, &booster{})
		paritytest.SetIsOneCommit(t, "*energy.WaterHeaterManagementServer", srv, map[datatype.AttributeID]any{
			whm.AttrHeatDemand:     uint8(whm.WaterHeaterHeatSourceImmersionElement1),
			whm.AttrTankPercentage: uint8(55),
			whm.AttrTankVolume:     uint16(120),
		})
	})
}
