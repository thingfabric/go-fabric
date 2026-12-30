// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device_test

import (
	"context"
	"errors"
	"testing"

	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/surface"
)

// TestIdentifyDeclarationStatesTheIdentifyType: an identifydef.Declare's
// Initial.IdentifyType is the device's IdentifyType in its endpoint.Spec;
// none states None. IdentifyTime — the assembler's countdown — and a
// value outside IdentifyTypeEnum are refused.
func TestIdentifyDeclarationStatesTheIdentifyType(t *testing.T) {
	t.Parallel()
	opts := device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("lamp")}
	d, err := device.NewOnOffLight(context.Background(), opts, identifydef.Declare{Initial: identifydef.Patch{IdentifyType: new(identifydef.IdentifyTypeVisibleIndicator)}})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Spec().IdentifyType; got != identifydef.IdentifyTypeVisibleIndicator {
		t.Errorf("Spec().IdentifyType = %d, want VisibleIndicator", got)
	}
	plain, err := device.NewOnOffLight(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := plain.Spec().IdentifyType; got != identifydef.IdentifyTypeNone {
		t.Errorf("Spec().IdentifyType without a declaration = %d, want None", got)
	}
	for name, decl := range map[string]identifydef.Declare{
		"IdentifyTime":                 {Initial: identifydef.Patch{IdentifyTime: new(uint16(5))}},
		"IdentifyType beyond Actuator": {Initial: identifydef.Patch{IdentifyType: new(identifydef.IdentifyTypeActuator + 1)}},
	} {
		if _, err := device.NewOnOffLight(context.Background(), opts, decl); !errors.Is(err, device.ErrConfiguration) {
			t.Errorf("%s: %v, want ErrConfiguration", name, err)
		}
	}
}
