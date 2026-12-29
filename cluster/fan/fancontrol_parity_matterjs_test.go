// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package fan_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"

	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// The FanControl entry of parity/schema.json, the matter.js HEAD pin.
type (
	snapElement = *paritytest.Element
	snapCluster = *paritytest.Cluster
)

func fanSnapshot(t *testing.T) snapCluster {
	t.Helper()
	return paritytest.ClusterSnapshot(t, fandef.ClusterID)
}

// conformance is the shared matter.js conformance evaluator.
var conformance = paritytest.Conformance

var featureByName = map[string]fandef.Feature{
	"SPD": fandef.FeatureMultiSpeed, "AUT": fandef.FeatureAuto, "RCK": fandef.FeatureRocking,
	"WND": fandef.FeatureWind, "STEP": fandef.FeatureStep, "DIR": fandef.FeatureAirflowDirection,
}

func TestParityMatterJS_FanControlRevisionIDsAndFeatures(t *testing.T) {
	t.Parallel()
	js := fanSnapshot(t)
	if fandef.Definition(versiontest.Profile()).Revision != js.Revision {
		t.Errorf("Revision = %d, want %d", fandef.Definition(versiontest.Profile()).Revision, js.Revision)
	}
	attrs := map[string]uint32{
		"FanMode": uint32(fandef.AttrFanMode), "FanModeSequence": uint32(fandef.AttrFanModeSequence), "PercentSetting": uint32(fandef.AttrPercentSetting),
		"PercentCurrent": uint32(fandef.AttrPercentCurrent), "SpeedMax": uint32(fandef.AttrSpeedMax), "SpeedSetting": uint32(fandef.AttrSpeedSetting),
		"SpeedCurrent": uint32(fandef.AttrSpeedCurrent), "RockSupport": uint32(fandef.AttrRockSupport), "RockSetting": uint32(fandef.AttrRockSetting),
		"WindSupport": uint32(fandef.AttrWindSupport), "WindSetting": uint32(fandef.AttrWindSetting), "AirflowDirection": uint32(fandef.AttrAirflowDirection),
	}
	writable := []datatype.AttributeID{fandef.AttrFanMode, fandef.AttrPercentSetting, fandef.AttrSpeedSetting, fandef.AttrRockSetting, fandef.AttrWindSetting, fandef.AttrAirflowDirection}
	for _, a := range js.Attributes {
		if a.ID >= 0xFFF0 {
			continue
		}
		id, ok := attrs[a.Name]
		if !ok || id != a.ID {
			t.Errorf("attribute %s (0x%04X) has constant 0x%04X (known %v)", a.Name, a.ID, id, ok)
		}
		if strings.HasPrefix(a.Access, "RW") != slices.Contains(writable, datatype.AttributeID(a.ID)) {
			t.Errorf("%s access %q disagrees with the server's writable set", a.Name, a.Access)
		}
		if strings.HasPrefix(a.Access, "RW") && !strings.HasSuffix(a.Access, "VO") {
			t.Errorf("%s access %q: the server writes everything at the Operate default", a.Name, a.Access)
		}
	}
	if len(js.Commands) != 1 || js.Commands[0].Name != "Step" || datatype.CommandID(js.Commands[0].ID) != fandef.CmdStep ||
		js.Commands[0].Conformance != "STEP" || js.Commands[0].Response != "status" {
		t.Errorf("matter.js commands %+v; the server serves Step (0, STEP, status)", js.Commands)
	}
	if len(js.Events) != 0 {
		t.Errorf("matter.js FanControl has %d events; the server lists none", len(js.Events))
	}
	if len(js.Features) != len(featureByName) {
		t.Errorf("matter.js has %d features, the server names %d", len(js.Features), len(featureByName))
	}
	for _, f := range js.Features {
		if want, ok := featureByName[f.Name]; !ok || uint32(want) != 1<<f.Bit || f.Conformance != "O" {
			t.Errorf("feature %+v has no matching optional constant", f)
		}
	}
}

// TestParityMatterJS_FanControlConformance builds every feature
// combination the constructor accepts and checks the attribute and
// command lists against each element's conformance.
func TestParityMatterJS_FanControlConformance(t *testing.T) {
	t.Parallel()
	js := fanSnapshot(t)
	built := 0
	for f := range fandef.Feature(1 << 6) {
		seq := fandef.FanModeSequenceOffLowMedHigh
		if f&fandef.FeatureAuto != 0 {
			seq = fandef.FanModeSequenceOffLowMedHighAuto
		}
		srv, err := fan.New(fan.Config{
			Version: versiontest.Profile(),
			Source:  &device{}, Features: f, Sequence: seq, SpeedMax: 5,
			RockSupport: fandef.RockRockRound, WindSupport: fandef.WindSleepWind,
		})
		if err != nil {
			t.Fatalf("features 0x%02X rejected: %v", f, err)
		}
		built++
		names := map[string]bool{}
		for n, bit := range featureByName {
			names[n] = f&bit != 0
		}
		check := func(kind string, elems []snapElement, served []uint32) {
			for _, e := range elems {
				if e.ID >= 0xFFF0 {
					continue
				}
				required, allowed := conformance(t, e.Conformance, names)
				has := slices.Contains(served, e.ID)
				if required && !has {
					t.Errorf("features 0x%02X: mandatory %s %s (%q) missing", f, kind, e.Name, e.Conformance)
				}
				if has && !allowed {
					t.Errorf("features 0x%02X: %s %s (%q) served but not allowed", f, kind, e.Name, e.Conformance)
				}
			}
		}
		check("attribute", js.Attributes, paritytest.Uint32s(srv.MatterDescribe().Attributes))
		check("command", js.Commands, paritytest.Uint32s(srv.MatterDescribe().AcceptedCommands))
		if fm, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(f) {
			t.Errorf("FeatureMap = %v, want 0x%02X", fm, f)
		}
	}
	if built != 64 {
		t.Errorf("built %d of 64 feature combinations", built)
	}
}

// TestParityMatterJS_FanControlConstraints pins the constraint texts of the
// snapshot and holds PercentSetting, SpeedSetting and SpeedMax against what
// the server and its constructor accept.
func TestParityMatterJS_FanControlConstraints(t *testing.T) {
	t.Parallel()
	js := fanSnapshot(t)
	got := map[string]string{}
	for _, a := range js.Attributes {
		got[a.Name] = a.Constraint
	}
	want := map[string]string{
		"PercentSetting": "max 100", "PercentCurrent": "max 100", "SpeedMax": "1 to 100",
		"SpeedSetting": "max speedMax", "SpeedCurrent": "max speedMax", "RockSupport": "min 1", "WindSupport": "min 1",
	}
	for name, c := range want {
		if got[name] != c {
			t.Errorf("%s constraint = %q in matter.js, the server enforces %q", name, got[name], c)
		}
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv := newFull(t, &device{})
	for _, w := range []struct {
		attr datatype.AttributeID
		ok   uint64
		bad  uint64
	}{
		{fandef.AttrPercentSetting, 100, 101},
		{fandef.AttrSpeedSetting, 10, 11}, // SpeedMax 10
	} {
		if _, err := srv.MatterWrite(ctx, w.attr, w.ok); err != nil {
			t.Errorf("0x%04X = %d rejected: %v", w.attr, w.ok, err)
		}
		if _, err := srv.MatterWrite(ctx, w.attr, w.bad); statusOf(t, err) != contract.StatusConstraintError {
			t.Errorf("0x%04X = %d: %v, want ConstraintError", w.attr, w.bad, err)
		}
	}
	for _, sm := range []uint8{0, 101} {
		if _, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: &device{}, Features: fandef.FeatureMultiSpeed, Sequence: fandef.FanModeSequenceOffHigh, SpeedMax: sm}); err == nil {
			t.Errorf("SpeedMax %d accepted against \"1 to 100\"", sm)
		}
	}
}

// TestParityMatterJS_FanControlDeviceTypes pins the three device types
// that mandate the cluster, and ExtractorHood's exclusion of RCK, WND and
// DIR (ExtractorHoodDt, requirement FanControl with the features RCK, WND
// and DIR of conformance "X", extractor-hood.element.ts:22-27).
func TestParityMatterJS_FanControlDeviceTypes(t *testing.T) {
	t.Parallel()
	for id, name := range map[uint16]string{
		uint16(fan.DeviceTypeFan): "Fan", uint16(fan.DeviceTypeAirPurifier): "AirPurifier", uint16(fan.DeviceTypeExtractorHood): "ExtractorHood",
	} {
		if got, _ := schema.DeviceTypeName(datatype.DeviceTypeID(id)); got != name {
			t.Errorf("device type 0x%04X is %q, want %q", id, got, name)
		}
		if !schema.DeviceTypeRequiresServerCluster(datatype.DeviceTypeID(id), fandef.ClusterID) {
			t.Errorf("%s does not mandate FanControl in the snapshot", name)
		}
	}
	for _, f := range []fandef.Feature{fandef.FeatureRocking, fandef.FeatureWind, fandef.FeatureAirflowDirection} {
		_, err := fan.New(fan.Config{
			Version: versiontest.Profile(),
			Source:  &device{}, DeviceType: fan.DeviceTypeExtractorHood, Features: f, Sequence: fandef.FanModeSequenceOffHigh,
			RockSupport: fandef.RockRockRound, WindSupport: fandef.WindSleepWind,
		})
		if err == nil {
			t.Errorf("ExtractorHood accepted feature 0x%02X", f)
		}
	}
}

// TestParityMatterJS_FanControlEnumValues pins the enum and bitmap values
// against matter.js (RockBitmap to FanModeSequenceEnum,
// fan-control.element.ts:76-118); the Step field tags (Direction, Wrap,
// LowestOff, fan-control.element.ts:71-73) are the definition's.
func TestParityMatterJS_FanControlEnumValues(t *testing.T) {
	t.Parallel()
	got := []uint8{
		uint8(fandef.FanModeOff), uint8(fandef.FanModeLow), uint8(fandef.FanModeMedium), uint8(fandef.FanModeHigh),
		uint8(fandef.FanModeOn), uint8(fandef.FanModeAuto), uint8(fandef.FanModeSmart),
		uint8(fandef.FanModeSequenceOffLowMedHigh), uint8(fandef.FanModeSequenceOffLowHigh), uint8(fandef.FanModeSequenceOffLowMedHighAuto),
		uint8(fandef.FanModeSequenceOffLowHighAuto), uint8(fandef.FanModeSequenceOffHighAuto), uint8(fandef.FanModeSequenceOffHigh),
		uint8(fandef.RockRockLeftRight), uint8(fandef.RockRockUpDown), uint8(fandef.RockRockRound),
		uint8(fandef.WindSleepWind), uint8(fandef.WindNaturalWind),
		uint8(fandef.StepDirectionIncrease), uint8(fandef.StepDirectionDecrease),
		uint8(fandef.AirflowDirectionForward), uint8(fandef.AirflowDirectionReverse),
	}
	want := []uint8{0, 1, 2, 3, 4, 5, 6, 0, 1, 2, 3, 4, 5, 1, 2, 4, 1, 2, 0, 1, 0, 1}
	if !slices.Equal(got, want) {
		t.Errorf("enum values %v, want %v", got, want)
	}
}
