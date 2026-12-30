// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokeconcentrationmeasurement"
	thermostatmodedef "thingfabric.dev/go-fabric/cluster/spec/thermostatmode"
	uidef "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestTheNextVersionServesItsDefinitions: a device of each type, built with the
// fixture's declarations at the next Matter version, serves each of its
// clusters by that version's definition: revision, features and the lists. So
// does a server of each other cluster whose definition is the version's own.
func TestTheNextVersionServesItsDefinitions(t *testing.T) {
	t.Parallel()
	p := versiontest.NextProfile()
	now := spec.DefinitionsOf(versiontest.Profile())
	served, rest := map[string]bool{}, 0
	for _, ty := range Types(p) {
		if _, ok := noFixture[ty.Name]; ok {
			continue
		}
		d, err := New(t.Context(), ty, optionsAt(ty.Name, versiontest.Next), testWith(t, ty.Name)...)
		if err != nil {
			t.Errorf("%s: %v", ty.Name, err)
			continue
		}
		for _, srv := range d.Servers() {
			id := srv.MatterDescribe().ID
			def := spec.DefinitionsOf(p).Cluster(id)
			if def == nil {
				t.Errorf("%s serves 0x%04X, which the version does not have", ty.Name, id)
				continue
			}
			if def != now.Cluster(id) {
				served[def.Name] = true
			}
			checkServesDefinition(t, ty.Name, srv, def)
		}
	}
	for id := range datatype.ClusterID(0x1000) {
		def := spec.DefinitionsOf(p).Cluster(id)
		if def == nil || def == now.Cluster(id) || served[def.Name] {
			continue
		}
		// A cluster no fixture serves: a server's elements by its definition,
		// with the smallest selection the version allows.
		features, ok := smallestSelection(def)
		if !ok {
			t.Errorf("%s: no selection of two features or less is legal", def.Name)
			continue
		}
		inst, err := specserver.NewElements(def, specserver.Selection{Features: features})
		if err != nil {
			t.Errorf("%s: %v", def.Name, err)
			continue
		}
		checkServesDefinition(t, "no device type", elementsServer{inst}, def)
		rest++
	}
	if len(served) == 0 || rest == 0 {
		t.Errorf("%d clusters served by fixtures and %d without: the test compares nothing", len(served), rest)
	}
}

// smallestSelection is the first legal FeatureMap of def with no, one or two
// features.
func smallestSelection(def *spec.Cluster) (uint32, bool) {
	masks := make([]uint32, 1, 1+len(def.Features)) // the first is no feature
	for i := range def.Features {
		masks = append(masks, 1<<def.Features[i].Bit)
	}
	for _, a := range masks {
		for _, b := range masks {
			if spec.CheckFeatures(def, a|b) == nil {
				return a | b, true
			}
		}
	}
	return 0, false
}

// elementsServer answers what a cluster's elements alone answer.
type elementsServer struct{ *specserver.Elements }

func (s elementsServer) MatterRead(_ context.Context, id datatype.AttributeID) (any, bool) {
	return s.ReadGlobal(id)
}

func (elementsServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, nil
}

func (elementsServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// checkServesDefinition holds what srv serves to def: revision and features,
// every listed element defined, and every one the features demand listed, but
// for a command the server says it has no handler of: a fixture has none.
func checkServesDefinition(t *testing.T, device string, srv contract.ClusterServer, def *spec.Cluster) {
	t.Helper()
	at := contract.WithSubject(t.Context(), contract.InternalSubject())
	if rev, _ := srv.MatterRead(at, spec.AttrClusterRevision); rev != def.Revision {
		t.Errorf("%s: %s at revision %v, want %d", device, def.Name, rev, def.Revision)
	}
	v, _ := srv.MatterRead(at, spec.AttrFeatureMap)
	features, ok := v.(uint32)
	if err := spec.CheckFeatures(def, features); !ok || err != nil || features&^def.FeatureMask() != 0 {
		t.Errorf("%s: %s with FeatureMap %v: %v", device, def.Name, v, err)
	}
	demanded, err := specserver.NewElements(def, specserver.Selection{Features: features})
	if err != nil {
		t.Errorf("%s: %s: %v", device, def.Name, err)
		return
	}
	want, got := demanded.MatterDescribe(), srv.MatterDescribe()
	for _, id := range want.Attributes {
		if !slices.Contains(got.Attributes, id) {
			t.Errorf("%s: %s lacks attribute 0x%04X", device, def.Name, id)
		}
	}
	for _, id := range got.Attributes {
		if def.Attribute(id) == nil {
			t.Errorf("%s: %s lists attribute 0x%04X, which the version does not have", device, def.Name, id)
		}
	}
	stubs := []datatype.CommandID{}
	if r, ok := srv.(specserver.CommandImplementationReporter); ok {
		stubs = r.UnimplementedMandatoryCommands()
	}
	for _, id := range want.AcceptedCommands {
		if !slices.Contains(got.AcceptedCommands, id) && !slices.Contains(stubs, id) {
			t.Errorf("%s: %s lacks command 0x%02X", device, def.Name, id)
		}
	}
	for _, id := range got.AcceptedCommands {
		if def.Command(id, spec.Request) == nil {
			t.Errorf("%s: %s accepts command 0x%02X, which the version does not have", device, def.Name, id)
		}
	}
	for _, id := range want.Events {
		if !slices.Contains(got.Events, id) {
			t.Errorf("%s: %s lacks event 0x%02X", device, def.Name, id)
		}
	}
	for _, id := range got.Events {
		if def.Event(id) == nil {
			t.Errorf("%s: %s lists event 0x%02X, which the version does not have", device, def.Name, id)
		}
	}
}

// TestTheNextVersionsAccessors: the accessor of a cluster only the next
// version's device type lists is the device's server there, and nil at the
// current version, for the same declaration.
func TestTheNextVersionsAccessors(t *testing.T) {
	t.Parallel()
	versiontest.NextProfile()
	modes := thermostatmodedef.Declare{Initial: thermostatmodedef.Patch{
		SupportedModes: &[]thermostatmodedef.ModeOptionStruct{
			{Label: "Off", ModeTags: []thermostatmodedef.ModeTagStruct{{Value: thermostatmodedef.ModeTagOff}}},
			{Label: "Heat", Mode: 1, ModeTags: []thermostatmodedef.ModeTagStruct{{Value: thermostatmodedef.ModeTagHeat}}},
		},
		CurrentMode: new(uint8(1)),
	}}
	smoke := smokedef.Declare{Features: smokedef.FeatureLevelIndication, Initial: smokedef.Patch{
		LevelValue: new(smokedef.LevelValueLow), MeasurementMedium: new(smokedef.MeasurementMediumAir),
	}}
	for _, line := range []string{versiontest.Current, versiontest.Next} {
		mounted := func(name string, got bool) {
			t.Helper()
			if got != (line == versiontest.Next) {
				t.Errorf("Matter %s: %s is the device's server: %t", line, name, got)
			}
		}
		thermostat, err := NewThermostat(t.Context(), optionsAt("Thermostat", line), append(testWith(t, "Thermostat"), modes)...)
		if err != nil {
			t.Fatal(err)
		}
		mounted("Thermostat.ThermostatMode", thermostat.ThermostatMode() != nil)
		conditioner, err := NewRoomAirConditioner(t.Context(), optionsAt("RoomAirConditioner", line), append(testWith(t, "RoomAirConditioner"), modes)...)
		if err != nil {
			t.Fatal(err)
		}
		mounted("RoomAirConditioner.ThermostatMode", conditioner.ThermostatMode() != nil)
		heater, err := NewWaterHeater(t.Context(), optionsAt("WaterHeater", line), append(testWith(t, "WaterHeater"), modes, uidef.Declare{})...)
		if err != nil {
			t.Fatal(err)
		}
		mounted("WaterHeater.ThermostatMode", heater.ThermostatMode() != nil)
		mounted("WaterHeater.ThermostatUserInterfaceConfiguration", heater.ThermostatUserInterfaceConfiguration() != nil)
		alarm, err := NewSmokeCoAlarm(t.Context(), optionsAt("SmokeCoAlarm", line), append(testWith(t, "SmokeCoAlarm"), smoke)...)
		if err != nil {
			t.Fatal(err)
		}
		mounted("SmokeCoAlarm.SmokeConcentrationMeasurement", alarm.SmokeConcentrationMeasurement() != nil)
	}
}
