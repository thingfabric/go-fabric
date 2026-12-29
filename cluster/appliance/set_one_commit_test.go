// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package appliance_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/appliance"
	ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	lwc "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	mwo "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of two attributes is one
// commit. The dryer's set is of one attribute, SelectedDrynessLevel:
// the only one it accepts.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	washer, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{
		Version:    versiontest.Profile(),
		Features:   lwc.FeatureSpin | lwc.FeatureRinse,
		SpinSpeeds: []string{"400", "800"}, SupportedRinses: []lwc.NumberOfRinsesEnum{lwc.NumberOfRinsesNormal, lwc.NumberOfRinsesExtra},
		NumberOfRinses: lwc.NumberOfRinsesNormal,
	})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*appliance.WasherServer", washer, map[datatype.AttributeID]any{
		lwc.AttrSpinSpeedCurrent: uint8(1), lwc.AttrNumberOfRinses: uint8(lwc.NumberOfRinsesExtra),
	})
	microwave, err := appliance.NewMicrowaveOvenControl(appliance.MicrowaveConfig{
		Version:  versiontest.Profile(),
		Features: mwo.FeaturePowerAsNumber, Oven: &oven{}, MaxCookTime: 600,
		PowerSetting: 80, MinPower: 20, MaxPower: 80, PowerStep: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*appliance.MicrowaveServer", microwave, map[datatype.AttributeID]any{
		mwo.AttrCookTime: uint32(120), mwo.AttrPowerSetting: uint8(40),
	})
	dryer, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{Version: versiontest.Profile(), SupportedDrynessLevels: []ldc.DrynessLevelEnum{ldc.DrynessLevelLow, ldc.DrynessLevelExtra}})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*appliance.DryerServer", dryer, map[datatype.AttributeID]any{
		ldc.AttrSelectedDrynessLevel: uint8(ldc.DrynessLevelLow),
	})
}
