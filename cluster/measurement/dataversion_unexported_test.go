// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package measurement_test

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/contract"
)

// TestServersKeepTheirDataVersionUnexported holds review #23: a server's
// DataVersion is its own, reached through MatterDataVersion
// ([contract.ClusterDataVersion]) alone. The tracker is an unexported
// field, so neither Bump nor Current is in a server's method set, and no
// caller advances a version the server did not change.
func TestServersKeepTheirDataVersionUnexported(t *testing.T) {
	t.Parallel()
	for _, srv := range []contract.ClusterDataVersion{
		&measurement.TemperatureServer{}, &measurement.HumidityServer{}, &measurement.IlluminanceServer{},
		&measurement.PressureServer{}, &measurement.FlowServer{}, &measurement.SoilMeasurementServer{},
		&measurement.ElectricalPowerServer{}, &measurement.ElectricalEnergyServer{}, &measurement.AirQualityServer{},
		&measurement.PowerSourceServer{}, &measurement.PowerTopologyServer{},
		&measurement.CO2ConcentrationServer{}, &measurement.PM25ConcentrationServer{}, &measurement.PM10ConcentrationServer{},
		&measurement.COConcentrationServer{}, &measurement.NO2ConcentrationServer{}, &measurement.OzoneConcentrationServer{},
		&measurement.FormaldehydeConcentrationServer{}, &measurement.PM1ConcentrationServer{},
		&measurement.TVOCConcentrationServer{}, &measurement.RadonConcentrationServer{},
	} {
		typ := reflect.TypeOf(srv)
		for _, name := range []string{"Bump", "Current"} {
			if _, ok := typ.MethodByName(name); ok {
				t.Errorf("%v has the method %s: the DataVersion tracker is promoted into the server's API", typ, name)
			}
		}
		for i := range typ.Elem().NumField() {
			if f := typ.Elem().Field(i); f.Anonymous && f.Type == reflect.TypeFor[contract.DataVersionTracker]() {
				t.Errorf("%v embeds contract.DataVersionTracker", typ)
			}
		}
	}
}
