// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/alarm"
	"thingfabric.dev/go-fabric/cluster/alarmbase"
	"thingfabric.dev/go-fabric/cluster/appliance"
	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/modeselect"
	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/cluster/servicearea"
	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	ccldef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	cddef "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	ctdef "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	demdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	epdef "thingfabric.dev/go-fabric/cluster/spec/energypreference"
	ldcdef "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	mwocdef "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	mwomdef "thingfabric.dev/go-fabric/cluster/spec/microwaveovenmode"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	sadef "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	tadef "thingfabric.dev/go-fabric/cluster/spec/temperaturealarm"
	tcdef "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	whmgdef "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// The fake host ports of declaredCases, in the generated types.
type (
	fakePump   struct{}
	fakeValve  struct{}
	fakeModes2 struct{}
	fakeArea   struct{}
	fakeMover  struct{}
	fakePanel  struct{}
	fakeTemp   struct{}
	fakeOven   struct{}
	fakeBoost  struct{}
	fakeSmoke  struct{}
)

func (fakePump) PumpState(context.Context) pumpdef.State                           { return pumpdef.State{} }
func (fakePump) SetOperationMode(context.Context, pumpdef.OperationModeEnum) error { return nil }

func (fakeValve) CurrentState(context.Context) (valvedef.ValveStateEnum, bool) { return 0, true }
func (fakeValve) TargetState(context.Context) (valvedef.ValveStateEnum, bool)  { return 0, true }
func (fakeValve) OpenDuration(context.Context) (uint32, bool)                  { return 0, false }
func (fakeValve) RemainingDuration(context.Context) (uint32, bool)             { return 0, false }
func (fakeValve) DefaultOpenDuration(context.Context) (uint32, bool)           { return 0, false }
func (fakeValve) SetDefaultOpenDuration(context.Context, *uint32) error        { return nil }
func (fakeValve) Open(context.Context, valvedef.OpenRequest) error             { return nil }
func (fakeValve) Close(context.Context) error                                  { return nil }

func (fakeModes2) ModeDescription(context.Context) string      { return "Speed" }
func (fakeModes2) ModeNamespace(context.Context) (uint8, bool) { return 0, false }
func (fakeModes2) CurrentMode(context.Context) uint8           { return 0 }
func (fakeModes2) ChangeToMode(context.Context, uint8) error   { return nil }
func (fakeModes2) SupportedModes(context.Context) []msdef.ModeOptionStruct {
	return []msdef.ModeOptionStruct{{Label: "Low", Mode: 0}, {Label: "High", Mode: 1}}
}

func (fakeArea) SelectAreas(context.Context, []uint32) (sadef.SelectAreasStatus, string, error) {
	return 0, "", nil
}

func (fakeArea) SkipArea(context.Context, uint32) (sadef.SkipAreaStatus, string, error) {
	return 0, "", nil
}

func (fakeMover) MoveTo(context.Context, ccldef.TargetPositionEnum) error { return nil }
func (fakeMover) Stop(context.Context) error                              { return nil }

func (fakePanel) SetTarget(context.Context, *uint16, *bool, *cddef.ThreeLevelAutoEnum) error {
	return nil
}

func (fakePanel) Step(context.Context, cddef.StepDirectionEnum, uint16, *cddef.ThreeLevelAutoEnum) error {
	return nil
}

func (fakeTemp) SetTemperature(context.Context, *int16, *uint8) error { return nil }

func (fakeOven) OperationalState(context.Context) uint8   { return 0 }
func (fakeOven) NormalMode(context.Context) (uint8, bool) { return 0, true }

func (fakeOven) SupportedMode(context.Context, uint8) bool { return true }

func (fakeOven) StartSupported(context.Context) bool { return false }

func (fakeOven) SetCookingParameters(context.Context, uint8, uint32, bool, *uint8, *uint8) error {
	return nil
}

func (fakeOven) ModifyCookTime(context.Context, uint32) error { return nil }

func (fakeBoost) Boost(context.Context, whmgdef.WaterHeaterBoostInfoStruct) error { return nil }
func (fakeBoost) CancelBoost(context.Context) error                               { return nil }

func (fakeSmoke) SmokeCOState(context.Context) smokedef.State { return smokedef.State{} }

// declaredCases are TestSelfHeldDefaults' cases of the servers whose
// ports are on the declaration: the declaration with its port (or, for a
// server that needs none, its Initial) mounts the module's server.
func declaredCases() []struct {
	cluster datatype.ClusterID
	build   func() (*Device, error)
	want    any
} {
	maxCook := uint32(3600)
	levels := []ldcdef.DrynessLevelEnum{ldcdef.DrynessLevelLow, ldcdef.DrynessLevelExtra}
	normal := []mwomdef.ModeOptionStruct{
		{Label: "Normal", Mode: 0, ModeTags: []mwomdef.ModeTagStruct{{Value: mwomdef.ModeTagNormal}}},
		{Label: "Defrost", Mode: 1, ModeTags: []mwomdef.ModeTagStruct{{Value: mwomdef.ModeTagDefrost}}},
	}
	power := uint8(100)
	critical := int16(1000)
	balances := []epdef.BalanceStruct{{Step: 0}, {Step: 100}}
	priorities := []epdef.EnergyPriorityEnum{epdef.EnergyPriorityComfort, epdef.EnergyPriorityEfficiency}
	minT, maxT, setT := int16(0), int16(10000), int16(5000)
	heater := whmgdef.WaterHeaterHeatSourceImmersionElement1
	return []struct {
		cluster datatype.ClusterID
		build   func() (*Device, error)
		want    any
	}{
		{pumpdef.ClusterID, func() (*Device, error) {
			return newWith(PumpType(versiontest.Profile()), testOptions("pump"), pumpdef.Declare{Features: pumpdef.FeatureConstantPressure, StateSource: fakePump{}})
		}, (*pump.Server)(nil)},
		{valvedef.ClusterID, func() (*Device, error) {
			return New(context.Background(), WaterValveType(versiontest.Profile()), testOptions("valve"), valvedef.Declare{StateSource: fakeValve{}})
		}, (*valve.Server)(nil)},
		{msdef.ClusterID, func() (*Device, error) {
			return newWith(ModeSelectType(versiontest.Profile()), testOptions("ms"), msdef.Declare{ModeSource: fakeModes2{}})
		}, (*modeselect.Server)(nil)},
		{sadef.ClusterID, func() (*Device, error) {
			return newWith(RoboticVacuumCleanerType(versiontest.Profile()), testOptions("sa"), sadef.Declare{Selector: fakeArea{}})
		}, (*servicearea.Server)(nil)},
		{ccldef.ClusterID, func() (*Device, error) {
			return newWith(ClosureType(versiontest.Profile()), testOptions("cc"), ccldef.Declare{
				Features: ccldef.FeaturePositioning | ccldef.FeatureVentilation, Mover: fakeMover{},
			})
		}, (*closure.ControlServer)(nil)},
		{cddef.ClusterID, func() (*Device, error) {
			res, step := uint16(100), uint16(1000)
			return newWith(ClosurePanelType(versiontest.Profile()), testOptions("cd"), cddef.Declare{
				Features: cddef.FeaturePositioning | cddef.FeatureTranslation, DimensionHandler: fakePanel{},
				Initial: cddef.Patch{Resolution: &res, StepValue: &step},
			})
		}, (*closure.DimensionServer)(nil)},
		{tcdef.ClusterID, func() (*Device, error) {
			return New(context.Background(), TemperatureControlledCabinetType(versiontest.Profile()), testOptions("tc"), tcdef.Declare{
				Features: tcdef.FeatureTemperatureNumber, TemperatureSetter: fakeTemp{},
				Initial: tcdef.Patch{MinTemperature: &minT, MaxTemperature: &maxT, TemperatureSetpoint: &setT},
			})
		}, (*thermo.TemperatureControlServer)(nil)},
		{mwocdef.ClusterID, func() (*Device, error) {
			return newWith(MicrowaveOvenType(versiontest.Profile()), testOptions("mwoc"), mwocdef.Declare{
				Features: mwocdef.FeaturePowerAsNumber, Oven: fakeOven{}, Initial: mwocdef.Patch{MaxCookTime: &maxCook, PowerSetting: &power},
			})
		}, (*appliance.MicrowaveServer)(nil)},
		{mwomdef.ClusterID, func() (*Device, error) {
			return newWith(MicrowaveOvenType(versiontest.Profile()), testOptions("mwom"), mwocdef.Declare{Features: mwocdef.FeaturePowerAsNumber},
				mwomdef.Declare{Initial: mwomdef.Patch{SupportedModes: &normal}})
		}, (*modebase.Server)(nil)},
		{whmgdef.ClusterID, func() (*Device, error) {
			return newWith(WaterHeaterType(versiontest.Profile()), testOptions("whmg"), withFeatures(0x0201, 1),
				whmgdef.Declare{Booster: fakeBoost{}, Initial: whmgdef.Patch{HeaterTypes: &heater}})
		}, (*energy.WaterHeaterManagementServer)(nil)},
		{demdef.ClusterID, func() (*Device, error) {
			return newWith(DeviceEnergyManagementType(versiontest.Profile()), testOptions("dem"),
				demdef.Declare{Features: demdef.FeaturePowerForecastReporting, DemManager: energy.NopDemManager{}})
		}, (*energy.DeviceEnergyManagementServer)(nil)},
		{ldcdef.ClusterID, func() (*Device, error) {
			return newWith(LaundryDryerType(versiontest.Profile()), testOptions("ldc"), ldcdef.Declare{Initial: ldcdef.Patch{SupportedDrynessLevels: &levels}})
		}, (*appliance.DryerServer)(nil)},
		{smokedef.ClusterID, func() (*Device, error) {
			return New(context.Background(), SmokeCoAlarmType(versiontest.Profile()), testOptions("smoke"), smokedef.Declare{Features: smokedef.FeatureSmokeAlarm, StateSource: fakeSmoke{}})
		}, (*alarm.Server)(nil)},
		{tadef.ClusterID, func() (*Device, error) {
			return New(context.Background(), TemperatureControlledCabinetType(versiontest.Profile()), testOptions("ta"), tadef.Declare{
				Features: tadef.FeatureOverTemperature, Initial: tadef.Patch{CriticalOverTemperatureThreshold: &critical},
			})
		}, (*alarmbase.Server)(nil)},
		{ctdef.ClusterID, func() (*Device, error) {
			return New(context.Background(), ElectricalEnergyTariffType(versiontest.Profile()), testOptions("ct"), ctdef.Declare{Features: ctdef.FeaturePricing})
		}, (*energy.CommodityTariffServer)(nil)},
		{bsdef.ClusterID, func() (*Device, error) {
			return New(context.Background(), ContactSensorType(versiontest.Profile()), testOptions("bs"), bsdef.Declare{Features: bsdef.FeatureChangeEvent})
		}, (*measurement.HeldBooleanState)(nil)},
		{epdef.ClusterID, func() (*Device, error) {
			zero := uint8(0)
			return New(context.Background(), ThermostatType(versiontest.Profile()), testOptions("ep"), withFeatures(0x0201, uint32(tdef.FeatureHeating)), epdef.Declare{
				Features: epdef.FeatureEnergyBalance,
				Initial:  epdef.Patch{EnergyBalances: &balances, EnergyPriorities: &priorities, CurrentEnergyBalance: &zero},
			})
		}, (*energy.PreferenceServer)(nil)},
	}
}

var _ = specserver.ErrNotHeld
