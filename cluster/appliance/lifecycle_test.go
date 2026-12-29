// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package appliance_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/appliance"
	ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	lwc "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	mwo "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestWrappersForwardTheLifecycle: the three servers start and close the
// specserver.Server they wrap.
func TestWrappersForwardTheLifecycle(t *testing.T) {
	t.Parallel()
	dryer, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{Version: versiontest.Profile(), SupportedDrynessLevels: []ldc.DrynessLevelEnum{ldc.DrynessLevelLow}})
	if err != nil {
		t.Fatal(err)
	}
	washer, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{Version: versiontest.Profile(), Features: lwc.FeatureSpin, SpinSpeeds: []string{"Off"}})
	if err != nil {
		t.Fatal(err)
	}
	for name, srv := range map[string]contract.Lifecycle{"dryer": dryer, "washer": washer, "microwave": newMicrowave(t, &oven{}, mwo.FeaturePowerAsNumber)} {
		if err := srv.MatterStart(t.Context()); err != nil {
			t.Errorf("%s: MatterStart: %v", name, err)
		}
		if err := srv.MatterClose(t.Context()); err != nil {
			t.Errorf("%s: MatterClose: %v", name, err)
		}
	}
}
