// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

const allColorFeatures = ccdef.FeatureHueSaturation | ccdef.FeatureEnhancedHue |
	ccdef.FeatureColorLoop | ccdef.FeatureXy | ccdef.FeatureColorTemperature

// validSelection is the ColorControl conformance of the features: HS is
// "EHUE, O" and EHUE "CL, O".
func validSelection(f ccdef.Feature) bool {
	if f&ccdef.FeatureEnhancedHue != 0 && f&ccdef.FeatureHueSaturation == 0 {
		return false
	}
	return f&ccdef.FeatureColorLoop == 0 || f&ccdef.FeatureEnhancedHue != 0
}

// TestParityMatterJS_ColorControlEveryFeatureSelection builds the server
// for each of the 32 feature selections and holds every one the
// conformance allows against the element file through the generated
// definition (spectest.CheckServer: FeatureMap, ClusterRevision, the
// attribute and command lists by conformance, the write privileges, the
// read-only writes); a selection the conformance forbids is refused.
func TestParityMatterJS_ColorControlEveryFeatureSelection(t *testing.T) {
	t.Parallel()
	spectest.CheckDefinition(t, versiontest.Profile(), ccdef.Definition(versiontest.Profile()))
	for f := range ccdef.Feature(1 << 5) {
		srv, err := light.New(light.Config{Version: versiontest.Profile(), Features: f, MinMireds: 153, MaxMireds: 500, InitialMireds: 250})
		want := f
		if f == 0 {
			want = ccdef.FeatureColorTemperature // zero is CT only
		}
		if !validSelection(want) {
			if !errors.Is(err, light.ErrColorFeatures) {
				t.Errorf("features 0b%05b: err %v, want ErrColorFeatures", f, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("features 0b%05b: %v", f, err)
		}
		spectest.CheckServer(t, srv, ccdef.Definition(versiontest.Profile()), uint32(want))
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrColorCapabilities); v != uint16(want) {
			t.Errorf("features 0b%05b: ColorCapabilities %v, want the FeatureMap (matter.js initialize)", f, v)
		}
		if !slices.Contains(srv.MatterDescribe().Attributes, ccdef.AttrRemainingTime) {
			t.Errorf("features 0b%05b: RemainingTime not served", f)
		}
	}
}

// TestParityMatterJS_ExtendedColorLightFeatures pins the bits of the five
// features against the snapshot, and that a server with the features of
// matter.js's ExtendedColorLight (devices/extended-color-light.ts:
// ColorControlServer.with("Xy", "ColorTemperature") with remainingTime
// mandatory) serves CurrentX, CurrentY, ColorTemperatureMireds and
// RemainingTime and accepts MoveToColor, MoveColor, StepColor, StopMoveStep
// and MoveToColorTemperature.
func TestParityMatterJS_ExtendedColorLightFeatures(t *testing.T) {
	t.Parallel()
	js := paritytest.ClusterSnapshot(t, ccdef.ClusterID)
	for name, bit := range map[string]ccdef.Feature{
		"HS": ccdef.FeatureHueSaturation, "EHUE": ccdef.FeatureEnhancedHue, "CL": ccdef.FeatureColorLoop,
		"XY": ccdef.FeatureXy, "CT": ccdef.FeatureColorTemperature,
	} {
		found := false
		for _, f := range js.Features {
			if f.Name == name {
				found = true
				if ccdef.Feature(1)<<f.Bit != bit {
					t.Errorf("feature %s bit %d, module 0x%X", name, f.Bit, bit)
				}
			}
		}
		if !found {
			t.Errorf("feature %s not in the snapshot", name)
		}
	}
	srv := mustServer(light.New(light.Config{Version: versiontest.Profile(), Features: ccdef.FeatureXy | ccdef.FeatureColorTemperature}))
	for _, id := range []datatype.AttributeID{ccdef.AttrCurrentX, ccdef.AttrCurrentY, ccdef.AttrRemainingTime, ccdef.AttrColorTemperatureMireds} {
		if !slices.Contains(srv.MatterDescribe().Attributes, id) {
			t.Errorf("XY+CT server lacks 0x%04X", id)
		}
	}
	for _, id := range []datatype.CommandID{ccdef.CmdMoveToColor, ccdef.CmdMoveColor, ccdef.CmdStepColor, ccdef.CmdStopMoveStep, ccdef.CmdMoveToColorTemperature} {
		if !slices.Contains(srv.MatterDescribe().AcceptedCommands, id) {
			t.Errorf("XY+CT server does not accept 0x%02X", id)
		}
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrColorMode); v != uint8(light.ColorModeXY) {
		t.Errorf("XY+CT server starts in mode %v, want XY (matter.js default EnhancedColorMode)", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrCurrentX); v != uint16(24939) {
		t.Errorf("CurrentX starts at %v, want matter.js's 24939", v)
	}
}

// TestColorControlUnsupportedCommandAndInitialMode: a command the feature
// selection does not serve is UNSUPPORTED_COMMAND; an initial mode of a
// missing feature is refused.
func TestColorControlUnsupportedCommandAndInitialMode(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))
	for _, cmd := range []datatype.CommandID{ccdef.CmdMoveToHue, ccdef.CmdMoveToColor, ccdef.CmdEnhancedMoveHue, ccdef.CmdColorLoopSet} {
		_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, nil)
		if !statusIs(err, contract.StatusUnsupportedCommand) {
			t.Errorf("CT-only command 0x%02X: %v, want UNSUPPORTED_COMMAND", cmd, err)
		}
	}
	mode := light.ColorModeXY
	if _, err := light.New(light.Config{Version: versiontest.Profile(), InitialColorMode: &mode}); !errors.Is(err, light.ErrColorFeatures) {
		t.Errorf("XY initial mode on a CT server: %v", err)
	}
	ehue := light.ColorModeEnhancedHueSaturation
	srv, err := light.New(light.Config{
		Version:  versiontest.Profile(),
		Features: ccdef.FeatureHueSaturation | ccdef.FeatureEnhancedHue, InitialColorMode: &ehue,
	})
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrColorMode); m != uint8(0) {
		t.Errorf("ColorMode %v in the enhanced mode, want hue and saturation (0)", m)
	}
	if m, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrEnhancedColorMode); m != uint8(3) {
		t.Errorf("EnhancedColorMode %v, want 3", m)
	}
	if _, err := light.New(light.Config{Version: versiontest.Profile(), Features: ccdef.FeatureColorLoop}); err == nil {
		t.Error("New accepted CL without EHUE")
	}
}

// TestColorControlNegativeWrites is the behavioural negative-write table
// for the attributes the full feature set adds: every colour attribute is
// read-only (UNSUPPORTED_WRITE), Options refuses an undefined bit and the
// writable ones take their privileges from the element file.
func TestColorControlNegativeWrites(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.Config{Version: versiontest.Profile(), Features: allColorFeatures}))
	for _, id := range []datatype.AttributeID{
		ccdef.AttrCurrentHue, ccdef.AttrCurrentSaturation, ccdef.AttrCurrentX, ccdef.AttrCurrentY,
		ccdef.AttrEnhancedCurrentHue, ccdef.AttrEnhancedColorMode, ccdef.AttrColorMode, ccdef.AttrColorLoopActive,
		ccdef.AttrColorLoopDirection, ccdef.AttrColorLoopTime, ccdef.AttrColorLoopStartEnhancedHue,
		ccdef.AttrColorLoopStoredEnhancedHue, ccdef.AttrColorCapabilities, ccdef.AttrRemainingTime,
	} {
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), id, uint64(1)); !statusIs(err, contract.StatusUnsupportedWrite) {
			t.Errorf("write 0x%04X: %v, want UNSUPPORTED_WRITE", id, err)
		}
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrDriftCompensation, uint64(1)); !statusIs(err, contract.StatusUnsupportedAttribute) {
		t.Errorf("write DriftCompensation (not served): %v, want UNSUPPORTED_ATTRIBUTE", err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrOptions, uint64(2)); !statusIs(err, contract.StatusConstraintError) {
		t.Errorf("Options 0x02: %v, want CONSTRAINT_ERROR", err)
	}
	if got := max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[ccdef.AttrOptions]); got != 3 {
		t.Errorf("Options write privilege %d, want Operate", got)
	}
	if got := max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[ccdef.AttrStartUpColorTemperatureMireds]); got != 4 {
		t.Errorf("StartUpColorTemperatureMireds write privilege %d, want Manage", got)
	}
	xyOnly := mustServer(light.New(light.Config{Version: versiontest.Profile(), Features: ccdef.FeatureXy}))
	if _, err := xyOnly.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrStartUpColorTemperatureMireds, uint64(250)); !statusIs(err, contract.StatusUnsupportedAttribute) {
		t.Errorf("StartUpColorTemperatureMireds without CT: %v, want UNSUPPORTED_ATTRIBUTE", err)
	}
}
