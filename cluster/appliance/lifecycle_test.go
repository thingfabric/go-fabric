// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package appliance_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/appliance"
	ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	"thingfabric.dev/go-fabric/contract"
)

// TestWrappersForwardTheLifecycle (decision A35): the three servers start
// and close the specserver.Server they wrap.
func TestWrappersForwardTheLifecycle(t *testing.T) {
	t.Parallel()
	dryer, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{SupportedDrynessLevels: []ldc.DrynessLevelEnum{ldc.DrynessLevelLow}})
	if err != nil {
		t.Fatal(err)
	}
	washer, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{Features: appliance.WasherFeatureSpin, SpinSpeeds: []string{"Off"}})
	if err != nil {
		t.Fatal(err)
	}
	for name, srv := range map[string]contract.Lifecycle{"dryer": dryer, "washer": washer, "microwave": newMicrowave(t, &oven{}, appliance.MicrowaveFeaturePowerAsNumber)} {
		if err := srv.MatterStart(t.Context()); err != nil {
			t.Errorf("%s: MatterStart: %v", name, err)
		}
		if err := srv.MatterClose(t.Context()); err != nil {
			t.Errorf("%s: MatterClose: %v", name, err)
		}
	}
}
