// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package pump_test

import (
	"slices"
	"testing"

	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/datatype"
)

// TestAttributesSelectTheOptionals: Config.Attributes serves an optional
// attribute it lists; one of AUTO's limits serves the whole group under
// AUTO, and without AUTO a listed limit is its control feature's own —
// mandatory with the feature, not served without — rather than a refusal
// (the device kit hands the declaration's attributes through as they are).
func TestAttributesSelectTheOptionals(t *testing.T) {
	t.Parallel()
	attrs := func(cfg pump.Config) []datatype.AttributeID {
		t.Helper()
		srv, err := pump.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return srv.MatterDescribe().Attributes
	}
	d := &device{}
	if got := attrs(pump.Config{Version: versiontest.Profile(), Source: d, Features: pumpdef.FeatureConstantFlow, Attributes: []datatype.AttributeID{pumpdef.AttrPumpStatus}}); !slices.Contains(got, pumpdef.AttrPumpStatus) {
		t.Errorf("PumpStatus not served: %v", got)
	}
	auto := attrs(pump.Config{Version: versiontest.Profile(), Source: d, Features: pumpdef.FeatureConstantFlow | pumpdef.FeatureAutomatic, Attributes: []datatype.AttributeID{pumpdef.AttrMinConstSpeed}})
	if !slices.Contains(auto, pumpdef.AttrMaxConstTemp) {
		t.Errorf("one automatic limit under AUTO did not serve the group: %v", auto)
	}
	plainFlow := attrs(pump.Config{Version: versiontest.Profile(), Source: d, Features: pumpdef.FeatureConstantFlow, Attributes: []datatype.AttributeID{pumpdef.AttrMinConstSpeed}})
	if slices.Contains(plainFlow, pumpdef.AttrMinConstSpeed) {
		t.Errorf("a speed limit without SPD and AUTO is served: %v", plainFlow)
	}
}
