// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/closure"
	ccldef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/surface"
)

// thermostatAheadRows are the Thermostat rows of the "Ahead of matter.js"
// register and the feature each declares (thermo.Ahead).
// MatterScheduleConfiguration is no row: matter.js released it (#5044;
// TestAheadThermostatSchedulesNeedNoExtension).
var thermostatAheadRows = []struct {
	row     string
	feature thermostatdef.Feature
}{
	{"BD-chip-Thermostat-Events", thermostatdef.FeatureEvents},
}

// aheadThermostat builds a heating Thermostat with features. With
// MatterScheduleConfiguration the declaration carries the one schedule
// type the server needs to start (thermo's schedule configuration rules).
func aheadThermostat(key string, features thermostatdef.Feature, p *surface.Policies) (*Thermostat, error) {
	decl := thermostatdef.Declare{Features: thermostatdef.FeatureHeating | features}
	if features&thermostatdef.FeatureMatterScheduleConfiguration != 0 {
		types := []thermostatdef.ScheduleTypeStruct{{SystemMode: thermostatdef.SystemModeHeat, NumberOfSchedules: 1, ScheduleTypeFeatures: thermostatdef.ScheduleTypeFeaturesSupportsSetpoints}}
		one, transitions := uint8(1), uint8(4)
		decl.Initial = thermostatdef.Patch{ScheduleTypes: &types, NumberOfSchedules: &one, NumberOfScheduleTransitions: &transitions}
	}
	return NewThermostat(context.Background(), Options{StableKey: endpoint.StringKey(key), Name: key, Surface: *cmp.Or(p, &surface.Policies{Version: surface.Matter16})}, decl)
}

func TestAheadDeclarationsAreThermo(t *testing.T) {
	if !reflect.DeepEqual(aheadByCluster[thermostatdef.ClusterID], thermo.Ahead) {
		t.Fatal("the device layer's Thermostat declaration is not thermo.Ahead")
	}
	for _, r := range thermostatAheadRows {
		if got := thermo.Ahead.Row(surface.KindFeature, uint32(r.feature)); got != r.row {
			t.Errorf("thermo.Ahead names feature 0x%X as %q, want %q", uint32(r.feature), got, r.row)
		}
	}
	if !reflect.DeepEqual(aheadByCluster[ccldef.ClusterID], closure.Ahead) || !reflect.DeepEqual(aheadByCluster[valvedef.ClusterID], valve.Ahead) {
		t.Fatal("the device layer's ClosureControl or Valve declaration is not the server package's Ahead")
	}
	var want []string
	for _, s := range []surface.AheadSet{thermo.Ahead, closure.Ahead, valve.Ahead} {
		want = append(want, s.IDs()...)
	}
	slices.Sort(want)
	if !slices.Equal(aheadRows(), want) {
		t.Errorf("aheadRows() = %v, want %v", aheadRows(), want)
	}
}

func TestAheadThermostatDisabled(t *testing.T) {
	for _, r := range thermostatAheadRows {
		_, err := aheadThermostat("refused", r.feature, nil)
		if !errors.Is(err, surface.ErrExtensionNotEnabled) || !errors.Is(err, surface.ErrRefused) {
			t.Errorf("%s: err = %v, want ErrExtensionNotEnabled", r.row, err)
			continue
		}
		if !strings.Contains(err.Error(), r.row) {
			t.Errorf("%s: error %q does not name the row", r.row, err)
		}
		// Every other row enabled does not enable this one.
		others := slices.DeleteFunc(aheadRows(), func(id string) bool { return id == r.row })
		other := surface.Policies{Version: surface.Matter16, Extensions: surface.NewExtensions(others...)}
		if _, err := aheadThermostat("refused", r.feature, &other); !errors.Is(err, surface.ErrExtensionNotEnabled) {
			t.Errorf("%s: with only %v enabled, err = %v", r.row, others, err)
		}
	}
}

// TestAheadThermostatSchedulesNeedNoExtension: matter.js released
// MatterScheduleConfiguration (matter.js #5044), so the feature composes under the
// policies of the version alone, untagged. The ID BD-chip-Thermostat-Schedules names
// no declared row: enabling it does not change the surface.
func TestAheadThermostatSchedulesNeedNoExtension(t *testing.T) {
	const closed = "BD-chip-Thermostat-Schedules"
	if slices.Contains(aheadRows(), closed) || thermo.Ahead.Row(surface.KindFeature, uint32(thermostatdef.FeatureMatterScheduleConfiguration)) != "" {
		t.Fatalf("%s is still declared, or MSCH still names a row", closed)
	}
	plain, err := aheadThermostat("msch", thermostatdef.FeatureMatterScheduleConfiguration, nil)
	if err != nil {
		t.Fatalf("MSCH under policies that name the version alone: %v", err)
	}
	rep := plain.Surface()
	if c := clusterOf(rep, thermostatdef.ClusterID); c.FeatureMap&uint32(thermostatdef.FeatureMatterScheduleConfiguration) == 0 {
		t.Errorf("FeatureMap 0x%X lacks MSCH", c.FeatureMap)
	}
	for _, d := range rep.Decisions {
		if d.Reference.Ahead != "" {
			t.Errorf("decision %+v names a row", d)
		}
	}
	named := surface.Policies{Version: surface.Matter16, Extensions: surface.NewExtensions(closed)}
	withID, err := aheadThermostat("msch", thermostatdef.FeatureMatterScheduleConfiguration, &named)
	if err != nil {
		t.Fatalf("MSCH with the closed ID named: %v", err)
	}
	got := withID.Surface()
	if diff := surface.Diff(rep.Effective, got.Effective); len(diff) != 0 {
		t.Errorf("the closed ID changes the surface: %v", diff)
	}
}

// TestAheadThermostatNotSelected: a host that never selects an ahead
// feature builds under policies that name the version alone, its decisions name no
// register row, and its surface is the one it has with every row enabled.
func TestAheadThermostatNotSelected(t *testing.T) {
	plain, err := aheadThermostat("plain", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	all := surface.Policies{Version: surface.Matter16, Extensions: surface.NewExtensions(thermo.Ahead.IDs()...)}
	enabled, err := aheadThermostat("plain", 0, &all)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range plain.Surface().Decisions {
		if d.Reference.Ahead != "" {
			t.Errorf("decision %+v names a row", d)
		}
	}
	a, b := plain.Surface().Effective, enabled.Surface().Effective
	if diff := surface.Diff(a, b); len(diff) != 0 {
		t.Errorf("enabling rows the host does not select changes the surface: %v", diff)
	}
}

// TestAheadThermostatEnabled: with the row enabled the device builds, its
// FeatureMap carries the bit, the decisions tag the feature with the row,
// the reported cluster is what the wire serves, and the five lists differ
// from the device without the feature — the elements the row adds.
func TestAheadThermostatEnabled(t *testing.T) {
	plain, err := aheadThermostat("plain", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range thermostatAheadRows {
		p := surface.Policies{Version: surface.Matter16, Extensions: surface.NewExtensions(r.row)}
		d, err := aheadThermostat("ahead", r.feature, &p)
		if err != nil {
			t.Fatalf("%s: %v", r.row, err)
		}
		rep := d.Surface()
		c := clusterOf(rep, thermostatdef.ClusterID)
		if c.FeatureMap&uint32(r.feature) == 0 {
			t.Errorf("%s: FeatureMap 0x%X lacks 0x%X", r.row, c.FeatureMap, uint32(r.feature))
		}
		tagged := false
		for _, dec := range rep.Decisions {
			if dec.Kind == surface.KindFeature && dec.Cluster == thermostatdef.ClusterID && dec.ID == uint32(r.feature) {
				tagged = dec.Reference.Ahead == r.row && dec.Verdict == surface.Keep
			}
		}
		if !tagged {
			t.Errorf("%s: no kept feature decision tagged with the row", r.row)
		}
		topo, err := assembleAll([]*Device{d.Device})
		if err != nil {
			t.Fatal(err)
		}
		ep := topo.Bridged()[0]
		if wire := wireRead(t, topo, uint16(ep.ID))[thermostatdef.ClusterID]; !reflect.DeepEqual(c, wire) {
			t.Errorf("%s:\nsurface %+v\n   wire %+v", r.row, c, wire)
		}
		base := clusterOf(plain.Surface(), thermostatdef.ClusterID)
		if reflect.DeepEqual(c.Attributes, base.Attributes) && reflect.DeepEqual(c.Accepted, base.Accepted) &&
			reflect.DeepEqual(c.Generated, base.Generated) && reflect.DeepEqual(c.Events, base.Events) {
			t.Errorf("%s: the feature adds no element to the lists", r.row)
		}
	}
}
