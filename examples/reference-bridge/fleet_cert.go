// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"fmt"
	"math"

	"thingfabric.dev/go-fabric/cluster/spec"
	illdef "thingfabric.dev/go-fabric/cluster/spec/illuminancemeasurement"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	prsdef "thingfabric.dev/go-fabric/cluster/spec/pressuremeasurement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
)

// The default fleet's devices for clusters the module serves that no
// earlier device composed (certification wave 2026-12, D2): a light
// sensor, a pressure sensor, the ambient context sensing on the hall
// motion sensor (fleet_acs.go) and a network infrastructure manager
// (fleet_nim.go). Each comes after the devices before it, so those keep
// their endpoint numbers on an existing database.

// --- device: a light sensor -------------------------------------------------

// The light sensor's range in lux: 1 lx to 100 000 lx, IlluminanceMeasurement
// MeasuredValue 10 000·log10(lx)+1 (1 to 50 001).
const (
	illuminanceMinLux = 1.0
	illuminanceMaxLux = 100000.0
)

// illuminance is the IlluminanceMeasurement value of lux: 10 000·log10(lx)+1,
// clamped to the sensor's range; 0 (too dark to measure) below 1 lx.
func illuminance(lux float64) uint16 {
	if math.IsNaN(lux) || lux < illuminanceMinLux {
		return 0
	}
	return uint16(scaled(math.Log10(min(lux, illuminanceMaxLux)), 10000, 0, 50000) + 1) //nolint:gosec // clamped to uint16
}

// illuminanceDeclaration is an IlluminanceMeasurement starting at r (lux),
// a photodiode.
func (r *demoReading) illuminanceDeclaration() device.Declaration {
	v, lo, hi, tolerance := illuminance(r.reading()), illuminance(illuminanceMinLux), illuminance(illuminanceMaxLux), uint16(0)
	kind := illdef.LightSensorTypePhotodiode
	return illdef.Declare{Initial: illdef.Patch{
		MeasuredValue: new(spec.ValueOf(v)), MinMeasuredValue: new(spec.ValueOf(lo)), MaxMeasuredValue: new(spec.ValueOf(hi)),
		Tolerance: &tolerance, LightSensorType: new(spec.ValueOf(kind)),
	}}
}

// lightSensor builds the LightSensor the reading (lux) drives.
func (r *demoReading) lightSensor(ctx context.Context, opts device.Options) (*device.LightSensor, error) {
	d, err := device.NewLightSensor(ctx, opts, r.illuminanceDeclaration())
	if err != nil {
		return nil, err
	}
	srv := d.IlluminanceMeasurement()
	r.bind(func(v float64) error {
		return srv.Set(ctx, illdef.Patch{MeasuredValue: new(spec.ValueOf(illuminance(v)))})
	})
	return d, nil
}

// --- device: a pressure sensor ----------------------------------------------

// The pressure sensor's range, in PressureMeasurement's unit (0.1 kPa):
// 30 kPa to 110 kPa, a barometer's.
const (
	pressureMin int16 = 300
	pressureMax int16 = 1100
)

// pressure is a PressureMeasurement value of kPa (kPa × 10), clamped to the
// sensor's range.
func pressure(kPa float64) int16 {
	return int16(scaled(kPa, 10, int64(pressureMin), int64(pressureMax))) //nolint:gosec // clamped to int16
}

// pressureDeclaration is a PressureMeasurement starting at r (kPa),
// without the Extended feature.
func (r *demoReading) pressureDeclaration() device.Declaration {
	v, lo, hi, tolerance := pressure(r.reading()), pressureMin, pressureMax, uint16(0)
	return prsdef.Declare{Initial: prsdef.Patch{
		MeasuredValue: new(spec.ValueOf(v)), MinMeasuredValue: new(spec.ValueOf(lo)), MaxMeasuredValue: new(spec.ValueOf(hi)),
		Tolerance: &tolerance,
	}}
}

// pressureSensor builds the PressureSensor the reading (kPa) drives.
func (r *demoReading) pressureSensor(ctx context.Context, opts device.Options) (*device.PressureSensor, error) {
	d, err := device.NewPressureSensor(ctx, opts, r.pressureDeclaration())
	if err != nil {
		return nil, err
	}
	srv := d.PressureMeasurement()
	r.bind(func(v float64) error {
		return srv.Set(ctx, prsdef.Patch{MeasuredValue: new(spec.ValueOf(pressure(v)))})
	})
	return d, nil
}

// --- the camera variant's root battery ---------------------------------------

// rootBattery is the PowerSource with the Battery feature that --camera-sim
// mounts on the root (node.Config.RootServers): connectedhomeip's WebRTC
// provider cases run only against a battery-powered node, which they read
// from the PowerSource FeatureMap on endpoint 0 — "Power Source has to be
// on the Root Node" (src/python_testing/support_modules/webrtcp_testbase.py:190-196
// at 043d5633; TC-WEBRTCP-2.11, TC-WebRTCP-2.1). TESTING ONLY: the daemon
// runs on mains, the battery and its charge are simulated, fixed at
// 100 %. Its EndpointList is the root.
func rootBattery() (contract.ClusterServer, error) {
	decl, _ := batteryDeclaration(100).(psdef.Declare)
	initial := decl.Initial
	initial.EndpointList = &[]datatype.EndpointNumber{0}
	values := initial.AttributeValues()
	// BatPercentRemaining is the one optional attribute the declaration
	// sets ([BAT]); the others it sets are mandatory under Battery.
	optional := []datatype.AttributeID{psdef.AttrBatPercentRemaining}
	srv, err := specserver.New(psdef.Definition, specserver.Selection{Features: uint32(psdef.FeatureBattery), Attributes: optional},
		specserver.Config{Initial: values})
	if err != nil {
		return nil, fmt.Errorf("root battery: %w", err)
	}
	return srv, nil
}
