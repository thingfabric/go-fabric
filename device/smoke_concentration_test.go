// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	codef "thingfabric.dev/go-fabric/cluster/spec/carbonmonoxideconcentrationmeasurement"
	smokealarmdef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	smokecondef "thingfabric.dev/go-fabric/cluster/spec/smokeconcentrationmeasurement"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSmokeConcentrationMountsAsItsSibling: the concentration a smoke alarm
// gains with Matter 1.7 has the server its carbon monoxide has, and takes a
// measurement.
func TestSmokeConcentrationMountsAsItsSibling(t *testing.T) {
	t.Parallel()
	co := codef.Declare{Features: codef.FeatureNumericMeasurement, Initial: codef.Patch{
		MeasuredValue: new(spec.ValueOf(float32(1))), MeasurementUnit: new(codef.MeasurementUnitPpm), MeasurementMedium: new(codef.MeasurementMediumAir),
	}}
	smoke := smokecondef.Declare{Features: smokecondef.FeatureNumericMeasurement, Initial: smokecondef.Patch{
		MeasuredValue: new(spec.ValueOf(float32(1))), MeasurementUnit: new(smokecondef.MeasurementUnitDbpm), MeasurementMedium: new(smokecondef.MeasurementMediumAir),
	}}
	d, err := New(t.Context(), typesAt(versiontest.Of("1.7")).byName["SmokeCoAlarm"], optionsAt("SmokeCoAlarm", "1.7"), req("SmokeCoAlarm", smokealarmdef.Declare{Features: smokealarmdef.FeatureSmokeAlarm}, co, smoke)...)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := reflect.TypeOf(d.Server(codef.ClusterID)), reflect.TypeOf(d.Server(smokecondef.ClusterID)); a != b || b == nil {
		t.Fatalf("carbon monoxide mounts %v, smoke %v", a, b)
	}
	s := (&SmokeCoAlarm{Device: d}).SmokeConcentrationMeasurement()
	if err := s.Set(t.Context(), smokecondef.Patch{MeasuredValue: new(spec.ValueOf(float32(2.5)))}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(t.Context()); st.MeasuredValue == nil || *st.MeasuredValue != 2.5 || st.MeasurementUnit != smokecondef.MeasurementUnitDbpm {
		t.Errorf("the state %+v", st)
	}
}
