// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"testing"

	acsdef "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

// TestSensingValueErrorIsAConfigurationError: a value the kit's sensing
// server refuses under a selection it serves is the host's
// configuration error, not "the selection is not served".
func TestSensingValueErrorIsAConfigurationError(t *testing.T) {
	t.Parallel()
	hold := uint16(5)
	limits := occdef.HoldTimeLimitsStruct{HoldTimeMin: 10, HoldTimeMax: 100, HoldTimeDefault: 20}
	_, err := New(context.Background(), OccupancySensorType(versiontest.Profile()), Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("occ")}, occdef.Declare{
		Features: occdef.FeaturePassiveInfrared,
		Initial:  occdef.Patch{HoldTime: &hold, HoldTimeLimits: &limits},
	})
	if !errors.Is(err, ErrConfiguration) || errors.Is(err, ErrSelectionNotServed) {
		t.Errorf("OccupancySensing HoldTime outside its limits: %v, want ErrConfiguration and not ErrSelectionNotServed", err)
	}

	// 200 fits the config field and the server refuses it (chip's limit is
	// 10). A value the field cannot hold is left to the declaration's
	// Initial instead (TestConfigFillLeavesAValueItsFieldCannotHold).
	sdl := uint8(200)
	b := defaultBuild{
		version: versiontest.Profile(),
		def:     acsdef.Definition(versiontest.Profile()), initial: map[datatype.AttributeID]any{acsdef.AttrSimultaneousDetectionLimit: sdl},
	}
	b.opts.Features = uint32(acsdef.FeatureHumanActivity)
	if _, err := newAmbientContextServer(b); err == nil || errors.Is(err, ErrSelectionNotServed) {
		t.Errorf("AmbientContextSensing SimultaneousDetectionLimit 200: %v, want a configuration error", err)
	}
	b = defaultBuild{version: versiontest.Profile(), def: acsdef.Definition(versiontest.Profile()), initial: map[datatype.AttributeID]any{}}
	if _, err := newAmbientContextServer(b); !errors.Is(err, ErrSelectionNotServed) {
		t.Errorf("AmbientContextSensing without HA, OC, OI, AUD: %v, want ErrSelectionNotServed", err)
	}
}

// TestConfigFillLeavesAValueItsFieldCannotHold: a host Initial out of
// range for its configuration field is left alone, as take's doc says —
// not stored wrapped (0xFFFF as 255 in a uint8 field) and not consumed.
func TestConfigFillLeavesAValueItsFieldCannotHold(t *testing.T) {
	t.Parallel()
	var cfg struct{ SimultaneousDetectionLimit uint8 }
	initial := map[datatype.AttributeID]any{acsdef.AttrSimultaneousDetectionLimit: uint16(0xFFFF)}
	take(initial, acsdef.AttrSimultaneousDetectionLimit, &cfg.SimultaneousDetectionLimit)
	if cfg.SimultaneousDetectionLimit != 0 {
		t.Errorf("field = %d, want 0 (left alone)", cfg.SimultaneousDetectionLimit)
	}
	if _, ok := initial[acsdef.AttrSimultaneousDetectionLimit]; !ok {
		t.Error("the value its field cannot hold was consumed from Initial")
	}
	initial[acsdef.AttrSimultaneousDetectionLimit] = uint16(7)
	take(initial, acsdef.AttrSimultaneousDetectionLimit, &cfg.SimultaneousDetectionLimit)
	if _, ok := initial[acsdef.AttrSimultaneousDetectionLimit]; cfg.SimultaneousDetectionLimit != 7 || ok {
		t.Errorf("a value that fits: field %d, consumed %v; want 7, true", cfg.SimultaneousDetectionLimit, !ok)
	}
}
