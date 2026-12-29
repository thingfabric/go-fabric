// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package light_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// fullColorControl is a ColorControl server with every feature, under
// its typed server.
func fullColorControl(t *testing.T) (*ccdef.Server, *light.ColorControlServer) {
	t.Helper()
	srv, err := light.New(light.Config{
		Version: versiontest.Profile(),
		Features: ccdef.FeatureHueSaturation | ccdef.FeatureEnhancedHue | ccdef.FeatureColorLoop |
			ccdef.FeatureXy | ccdef.FeatureColorTemperature,
		MinMireds: 153, MaxMireds: 500, InitialMireds: 250,
	})
	if err != nil {
		t.Fatal(err)
	}
	return wrapseam.Wrap[ccdef.Server](srv), srv
}

// TestColorControlSetStartUpMireds: StartUpColorTemperatureMireds is the
// host's to set, a number or null; setting the value it holds reports
// nothing.
func TestColorControlSetStartUpMireds(t *testing.T) {
	t.Parallel()
	s, srv := fullColorControl(t)
	var changes [][]datatype.AttributeID
	defer s.OnChanged(func(_ context.Context, _ ccdef.State, change contract.Change) {
		ids := change.Attributes
		changes = append(changes, ids)
	})()

	set := func(v any) error {
		return srv.SetAttributes(context.Background(), specbase.Values{ccdef.AttrStartUpColorTemperatureMireds: v})
	}
	if err := set(uint16(300)); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(context.Background()).StartUpColorTemperatureMireds; got == nil || *got != 300 {
		t.Errorf("StartUpColorTemperatureMireds %v, want 300", got)
	}
	n := len(changes)
	if err := set(uint16(300)); err != nil || len(changes) != n {
		t.Errorf("the same value: %v, changes %v", err, changes)
	}
	if err := set(nil); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(context.Background()).StartUpColorTemperatureMireds; got != nil {
		t.Errorf("StartUpColorTemperatureMireds %v, want null", *got)
	}
	if len(changes) != n+1 {
		t.Errorf("changes %v, want one more report for null", changes)
	}
}

// TestColorControlSetColourModes: EnhancedColorMode alone sets ColorMode
// to its plain mode, both together are stored as given, and the 16-bit
// colour attributes are the host's to set.
func TestColorControlSetColourModes(t *testing.T) {
	t.Parallel()
	s, srv := fullColorControl(t)
	if err := srv.SetAttributes(context.Background(), specbase.Values{
		ccdef.AttrEnhancedColorMode:  uint8(light.ColorModeEnhancedHueSaturation),
		ccdef.AttrEnhancedCurrentHue: uint16(40000),
	}); err != nil {
		t.Fatal(err)
	}
	st := s.Get(context.Background())
	if st.EnhancedColorMode != ccdef.EnhancedColorModeEnhancedCurrentHueAndCurrentSaturation ||
		st.ColorMode != ccdef.ColorModeCurrentHueAndCurrentSaturation || st.EnhancedCurrentHue != 40000 {
		t.Errorf("after EnhancedColorMode alone: %+v", st)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{
		ccdef.AttrColorMode:         uint8(light.ColorModeXY),
		ccdef.AttrEnhancedColorMode: uint8(light.ColorModeXY),
		ccdef.AttrCurrentX:          uint16(20000),
		ccdef.AttrCurrentY:          uint16(21000),
		ccdef.AttrColorLoopTime:     uint16(30),
	}); err != nil {
		t.Fatal(err)
	}
	st = s.Get(context.Background())
	if st.ColorMode != ccdef.ColorModeCurrentXAndCurrentY || st.CurrentX != 20000 || st.CurrentY != 21000 || st.ColorLoopTime != 30 {
		t.Errorf("after both modes: %+v", st)
	}
}

// TestColorControlSetRefusesAModeWithoutItsFeature: a colour mode of a
// feature the server lacks is an invalid value, and nothing is stored.
func TestColorControlSetRefusesAModeWithoutItsFeature(t *testing.T) {
	t.Parallel()
	s := typedColorControl(t) // HS and CT only
	before := s.Get(context.Background())
	err := s.Underlying().(*light.ColorControlServer).SetAttributes(context.Background(), specbase.Values{ccdef.AttrColorMode: uint8(light.ColorModeXY)})
	if !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("ColorMode XY without XY: %v, want ErrInvalidValue", err)
	}
	if after := s.Get(context.Background()); after.ColorMode != before.ColorMode {
		t.Errorf("ColorMode moved to %v", after.ColorMode)
	}
}
