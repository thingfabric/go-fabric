// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"testing"

	colorcontrol "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lightcluster "thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/onoff"
	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	soildef "thingfabric.dev/go-fabric/cluster/spec/soilmeasurement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// What the module itself controls, held to its device types by the
// validator: every application device type the module's servers are built
// for (application_device_types_test.go), every built-in measurement kind,
// and the light and detector servers — each assembled as a host assembles
// it. A bridged endpoint's violations are its own; the root and the
// Aggregator carry no servers here.

// bridgedViolations assembles one bridged endpoint and returns its
// violations.
func bridgedViolations(t *testing.T, spec Spec) []DeviceTypeViolation {
	t.Helper()
	mgr, err := groups.NewManager(nopGroupStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(newInternalFakeStore(), Config{Version: versiontest.Profile(), VendorID: 1, ProductID: 1, Groups: mgr}, nil)
	if err != nil {
		t.Fatal(err)
	}
	topo, err := a.Assemble(context.Background(), []Snapshot{{Scope: "s", Endpoints: []Spec{spec}}})
	if err != nil {
		t.Fatal(err)
	}
	var out []DeviceTypeViolation
	all := ValidateDeviceTypes(topo)
	for i := range all {
		if all[i].Endpoint == topo.Bridged()[0].ID {
			out = append(out, all[i])
		}
	}
	return out
}

func TestApplicationDeviceTypesMeetTheirDeviceTypeRequirements(t *testing.T) {
	t.Parallel()
	for _, tc := range applicationDeviceCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := Spec{
				StableKey: StringKey(tc.name), DeviceType: tc.deviceType, FriendlyName: tc.name,
				Source: tc.source, Measurement: tc.measurement,
			}
			if tc.name == "SmokeCoAlarm" {
				// SmokeCoAlarm requires a PowerSource component endpoint (M,
				// min 1): a part, as matter.js composes it
				// (examples/device-smoke-co-alarm).
				spec.Parts = []Spec{{
					StableKey: StringKey(tc.name + ":battery"), DeviceType: 0x0011,
					PowerSource: measurementSource{contract.MeasurementBattery},
				}}
			}
			wantKinds(t, bridgedViolations(t, spec))
		})
	}
}

// measurementSource answers every measurement kind's source interfaces.
type measurementSource struct{ class contract.MeasurementClass }

func (m measurementSource) MatterMeasurementClass() contract.MeasurementClass    { return m.class }
func (measurementSource) MatterFloatValue(context.Context) (float64, bool)       { return 1, true }
func (measurementSource) MatterBoolValue(context.Context) (value, observed bool) { return true, true }

func (measurementSource) ActivePower(context.Context) (float64, bool) { return 1, true }

func (measurementSource) Voltage(context.Context) (float64, bool) { return 230, true }

func (measurementSource) Current(context.Context) (float64, bool) { return 1, true }

func (measurementSource) Frequency(context.Context) (float64, bool) { return 50, true }

func (measurementSource) Energy(context.Context) (float64, bool) { return 1, true }
func (measurementSource) HasEnergy() bool                        { return true }
func (measurementSource) MatterSwitchPositions() uint8           { return 2 }
func (measurementSource) MatterSwitchSupportsLongPress() bool    { return true }

// MatterSoilMoistureLimits makes the source a measurement.SoilMoistureSource:
// the SoilMoisture kind mounts nothing for a source without limits.
func (measurementSource) MatterSoilMoistureLimits() soildef.MeasurementAccuracyStruct {
	return soildef.MeasurementAccuracyStruct{
		MeasurementType: soildef.MeasurementTypeSoilMoisture, Measured: true, MaxMeasuredValue: 100,
		AccuracyRanges: []soildef.MeasurementAccuracyRangeStruct{{RangeMax: 100}},
	}
}

func TestMeasurementKindsMeetTheirDeviceTypeRequirements(t *testing.T) {
	t.Parallel()
	for class := contract.MeasurementClass(1); class < 64; class++ {
		kind, ok := contract.MeasurementKindFor(class)
		if !ok || kind.DeviceType == 0 {
			continue
		}
		t.Run(kind.Name, func(t *testing.T) {
			t.Parallel()
			wantKinds(t, bridgedViolations(t, Spec{
				StableKey: StringKey(kind.Name), DeviceType: kind.DeviceType, FriendlyName: kind.Name,
				Measurement: measurementSource{class}, PowerSource: measurementSource{contract.MeasurementBattery},
			}))
		})
	}
}

// lightingOnOff is a host's OnOff server with the Lighting feature.
func lightingOnOff() contract.ClusterServer {
	return dtServer{id: uint32(onoffdef.ClusterID), features: uint32(onoffdef.FeatureLighting), attrs: onoff.LightingAttributes(versiontest.Profile()), cmds: onoff.LightingCommands(versiontest.Profile())}
}

// TestLightServersMeetTheLightDeviceTypes: the module's LevelControl (with
// Lighting) and ColorControl servers carry ColorTemperatureLight with CT
// and ExtendedColorLight with XY and CT (matter.js
// devices/extended-color-light.ts: ColorControlServer.with("Xy",
// "ColorTemperature")) or every feature; a CT-only server still lacks the
// XY an ExtendedColorLight requires.
func TestLightServersMeetTheLightDeviceTypes(t *testing.T) {
	t.Parallel()
	const (
		ct  = colorcontrol.FeatureColorTemperature
		xy  = colorcontrol.FeatureXy
		all = ct | xy | colorcontrol.FeatureHueSaturation | colorcontrol.FeatureEnhancedHue | colorcontrol.FeatureColorLoop
	)
	servers := func(features colorcontrol.Feature) []contract.ClusterServer {
		return []contract.ClusterServer{
			lightingOnOff(),
			mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting})),
			mustServer(lightcluster.New(lightcluster.Config{
				Version:  versiontest.Profile(),
				Features: features, MinMireds: 153, MaxMireds: 500, InitialMireds: 300,
			})),
		}
	}
	for _, tc := range []struct {
		name     string
		dt       datatype.DeviceTypeID
		features colorcontrol.Feature
		want     []string
	}{
		{"ColorTemperatureLight", 0x010C, 0, nil},
		{"ColorTemperatureLight/all", 0x010C, all, nil},
		// XY is mandatory for ExtendedColorLight; a CT-only server does not
		// serve it.
		{"ExtendedColorLight/CT", 0x010D, ct, []string{"missing ColorControl.XY"}},
		{"ExtendedColorLight/XY+CT", 0x010D, xy | ct, nil},
		{"ExtendedColorLight/all", 0x010D, all, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantKinds(t, bridgedViolations(t, Spec{
				StableKey: StringKey(tc.name), DeviceType: tc.dt, FriendlyName: tc.name,
				Source: deviceTypeSource{dt: tc.dt, servers: servers(tc.features)},
			}), tc.want...)
		})
	}
}

// TestBooleanStateServerMeetsTheDetectorDeviceTypes: Water Leak Detector,
// Water Freeze Detector and Rain Sensor require BooleanState's StateChange
// event, which the module's BooleanState server lists.
func TestBooleanStateServerMeetsTheDetectorDeviceTypes(t *testing.T) {
	t.Parallel()
	for name, dt := range map[string]uint16{"WaterLeakDetector": 0x0043, "WaterFreezeDetector": 0x0041, "RainSensor": 0x0044} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := mustServer(measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Version: versiontest.Profile(), Features: bsdef.FeatureChangeEvent, Source: measurementSource{contract.MeasurementContact}}))
			wantKinds(t, bridgedViolations(t, Spec{
				StableKey: StringKey(name), DeviceType: datatype.DeviceTypeID(dt), FriendlyName: name,
				Source: deviceTypeSource{dt: datatype.DeviceTypeID(dt), servers: []contract.ClusterServer{server}},
			}))
		})
	}
}
