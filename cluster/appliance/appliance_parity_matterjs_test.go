// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package appliance_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/appliance"
	"thingfabric.dev/go-fabric/cluster/spec"
	ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	lwc "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	mwo "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestParityMatterJS_ApplianceServers builds every feature selection and
// optional element of the three clusters and holds each server against
// the matter.js conformance of its definition (spectest.CheckServer).
func TestParityMatterJS_ApplianceServers(t *testing.T) {
	t.Parallel()
	rating := uint16(1000)
	for _, f := range []mwo.Feature{
		mwo.FeaturePowerAsNumber,
		mwo.FeaturePowerAsNumber | mwo.FeaturePowerNumberLimits,
		mwo.FeaturePowerInWatts,
	} {
		for _, more := range [][]datatype.CommandID{nil, {mwo.CmdAddMoreTime}} {
			for _, wr := range []*uint16{nil, &rating} {
				srv, err := appliance.NewMicrowaveOvenControl(appliance.MicrowaveConfig{
					Version:  versiontest.Profile(),
					Features: f, Oven: &oven{}, Commands: more, WattRating: wr,
					MaxCookTime: 3600, PowerSetting: 100, MinPower: 10, MaxPower: 100, PowerStep: 10,
					SupportedWatts: []uint16{600, 800}, SelectedWattIndex: 1,
				})
				if err != nil {
					t.Fatalf("0x%X: %v", f, err)
				}
				spectest.CheckServer(t, srv, mwo.Definition(versiontest.Profile()), uint32(f))
			}
		}
	}
	for _, f := range []lwc.Feature{lwc.FeatureSpin, lwc.FeatureRinse, lwc.FeatureSpin | lwc.FeatureRinse} {
		srv, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{
			Version:  versiontest.Profile(),
			Features: f, SpinSpeeds: []string{"Off", "800"}, SupportedRinses: []lwc.NumberOfRinsesEnum{lwc.NumberOfRinsesNormal}, NumberOfRinses: lwc.NumberOfRinsesNormal,
		})
		if err != nil {
			t.Fatalf("0x%X: %v", f, err)
		}
		spectest.CheckServer(t, srv, lwc.Definition(versiontest.Profile()), uint32(f))
	}
	dryer, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{Version: versiontest.Profile(), SupportedDrynessLevels: []ldc.DrynessLevelEnum{ldc.DrynessLevelNormal}})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, dryer, ldc.Definition(versiontest.Profile()), 0)
}

// TestParityMatterJS_ApplianceSnapshot pins the snapshot facts the servers
// rest on: the constraints chip's rules sit beside, the conformance and
// response of the two microwave commands, the default of the CookTime
// field, and the device types that carry each cluster.
func TestParityMatterJS_ApplianceSnapshot(t *testing.T) {
	t.Parallel()
	js := paritytest.ClusterSnapshot(t, mwo.ClusterID)
	if a := js.Attribute(t, "MaxCookTime"); a.Constraint != "1 to 86400" || a.Quality != "F" {
		t.Errorf("MaxCookTime %+v", a)
	}
	if a := js.Attribute(t, "CookTime"); a.Constraint != "1 to maxCookTime" {
		t.Errorf("CookTime %+v", a)
	}
	if c := js.Command(t, "AddMoreTime"); c.Conformance != "O" || c.Response != "status" {
		t.Errorf("AddMoreTime %+v", c)
	}
	if c := js.Command(t, "SetCookingParameters"); c.Conformance != "M" || c.Response != "status" {
		t.Errorf("SetCookingParameters %+v", c)
	}
	w := paritytest.ClusterSnapshot(t, lwc.ClusterID)
	if a := w.Attribute(t, "SpinSpeedCurrent"); a.Constraint != "max 15" || a.Access != "RW VO" || a.Quality != "X" {
		t.Errorf("SpinSpeedCurrent %+v", a)
	}
	if a := w.Attribute(t, "SupportedRinses"); a.Constraint != "max 4" {
		t.Errorf("SupportedRinses %+v", a)
	}
	d := paritytest.ClusterSnapshot(t, ldc.ClusterID)
	if a := d.Attribute(t, "SelectedDrynessLevel"); a.Access != "RW VO" || a.Quality != "X" {
		t.Errorf("SelectedDrynessLevel %+v", a)
	}
	if a := d.Attribute(t, "SupportedDrynessLevels"); a.Constraint != "1 to 4" {
		t.Errorf("SupportedDrynessLevels %+v", a)
	}
	for _, c := range []struct {
		dt       datatype.DeviceTypeID
		cluster  datatype.ClusterID
		required bool
	}{
		{0x0079, mwo.ClusterID, true},  // MicrowaveOven
		{0x0073, lwc.ClusterID, false}, // LaundryWasher
		{0x007C, ldc.ClusterID, false}, // LaundryDryer
	} {
		if allowed, known := schema.DeviceTypeAllowsServerCluster(c.dt, c.cluster); !allowed || !known {
			t.Errorf("device type 0x%04X does not offer 0x%04X", c.dt, c.cluster)
		}
		if schema.DeviceTypeRequiresServerCluster(c.dt, c.cluster) != c.required {
			t.Errorf("device type 0x%04X requires 0x%04X: want %v", c.dt, c.cluster, c.required)
		}
	}
	if appliance.DefaultCookTime != 30 {
		t.Error("chip's kDefaultCookTimeSec is 30")
	}
	// The snapshot's CookTime field default agrees with chip's.
	for _, f := range mwo.Definition(versiontest.Profile()).Command(mwo.CmdSetCookingParameters, spec.Request).Fields {
		if f.Name == "CookTime" && f.Default != spec.NumberDefault(appliance.DefaultCookTime) {
			t.Errorf("CookTime default %v", f.Default)
		}
	}
}
