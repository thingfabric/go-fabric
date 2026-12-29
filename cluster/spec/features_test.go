// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec_test

import (
	"errors"
	"testing"

	demdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
)

func TestCheckFeatures(t *testing.T) {
	t.Parallel()
	const aa, bb, cc, dd, ee, ff = 1, 2, 4, 8, 16, 32
	cases := []struct {
		features uint32
		want     error
	}{
		{aa | ee, nil},
		{aa | cc | ee, nil},
		{aa | bb | cc | ee, nil},                 // "a+" allows more than one
		{1 << 6, spec.ErrUnknownFeature},         // an undefined bit
		{ee, spec.ErrFeatureSelection},           // group a needs one
		{aa, spec.ErrFeatureSelection},           // group b needs one
		{aa | ee | ff, spec.ErrFeatureSelection}, // group b allows one
		{aa | dd | ee, spec.ErrFeatureSelection}, // DD is "X"
		{bb | cc | ee, spec.ErrFeatureSelection}, // CC is "[AA]"
	}
	for _, tc := range cases {
		err := spec.CheckFeatures(testCluster, tc.features)
		if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("0b%06b: %v, want %v", tc.features, err, tc.want)
		}
	}
	mandatory := &spec.Cluster{Name: "M", Features: []spec.Feature{{Name: "M", Title: "Must", Conformance: op(schema.ConfMandatory)}}}
	if err := spec.CheckFeatures(mandatory, 0); !errors.Is(err, spec.ErrFeatureSelection) {
		t.Errorf("mandatory feature left out: %v", err)
	}
}

// TestCheckFeaturesFirstApplicableEntryGoverns: a feature's otherwise list
// is judged by its first applicable entry (matter.js
// IllegalFeatureCombinations.ts addOtherwiseRules :388-390), not by a later
// mandatory term. DeviceEnergyManagement's PFR is "[!PA].a, STA | PAU | FA |
// CON, O" and SFR "[!PA].a": without PA exactly one of PFR / SFR, and the
// STA | PAU | FA | CON term governs only where PA is present.
func TestCheckFeaturesFirstApplicableEntryGoverns(t *testing.T) {
	t.Parallel()
	const pa, pfr, sfr, sta, pau, fa, con = 1 << 0, 1 << 1, 1 << 2, 1 << 3, 1 << 4, 1 << 5, 1 << 6
	cases := []struct {
		name     string
		features uint32
		want     error
	}{
		{"SFR with the adjustments, no PA (TC-DEM-2.6 --featureSet 0x7C)", sfr | sta | pau | fa | con, nil},
		{"PFR with the adjustments, no PA", pfr | sta | pau | fa | con, nil},
		{"PA with PFR and the adjustments (the reference EVSE)", pa | pfr | sta | pau | fa | con, nil},
		{"PA alone", pa, nil},
		{"PFR and SFR together", pfr | sfr | sta, spec.ErrFeatureSelection},
		{"neither PFR nor SFR without PA", sta | pau, spec.ErrFeatureSelection},
		{"SFR next to PA", pa | sfr, spec.ErrFeatureSelection},
		{"PA with STA but no PFR", pa | sta, spec.ErrFeatureSelection},
	}
	for _, tc := range cases {
		err := spec.CheckFeatures(demdef.Definition(versiontest.Profile()), tc.features)
		if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s (0x%02X): %v, want %v", tc.name, tc.features, err, tc.want)
		}
	}
}

// TestDefinitionLookups covers the definition's finders.
func TestDefinitionLookups(t *testing.T) {
	t.Parallel()
	d := rvcrunmode.Definition(versiontest.Profile())
	if d.Attribute(rvcrunmode.AttrCurrentMode) == nil || d.Attribute(99) != nil {
		t.Error("Attribute")
	}
	if d.AttributeByName("currentMode") == nil || d.AttributeByName("nope") != nil {
		t.Error("AttributeByName")
	}
	if d.Command(rvcrunmode.CmdChangeToMode, spec.Response) != nil || d.CommandByName("ChangeToModeResponse") == nil ||
		d.CommandByName("nope") != nil {
		t.Error("Command")
	}
	if d.Event(0) != nil || d.Feature("DIRECTMODECH") == nil || d.Feature("DirectModeChange") == nil || d.Feature("x") != nil {
		t.Error("Event / Feature")
	}
	if d.FeatureMask() != 1|1<<20 {
		t.Errorf("FeatureMask 0x%X", d.FeatureMask())
	}
	bm := spec.Bitmap{Members: []spec.BitmapMember{{Bit: 0, Width: 1}, {Bit: 2, Width: 3}}}
	if bm.Defined() != 0b11101 {
		t.Errorf("Defined 0b%b", bm.Defined())
	}
	a := spec.Access{RW: spec.RWReadOptionalWrite}
	if !a.Readable() || !a.Writable() || a.ReadPrivilege() != datatype.PrivilegeView || a.WritePrivilege() != datatype.PrivilegeOperate {
		t.Error("Access defaults")
	}
	if (spec.Access{RW: spec.RWWrite}).Readable() || (spec.Access{RW: spec.RWRead}).Writable() {
		t.Error("Access rw")
	}
	if spec.DefinitionsOf(versiontest.Profile()).Cluster(rvcrunmode.ClusterID) != rvcrunmode.Definition(versiontest.Profile()) || spec.DefinitionsOf(versiontest.Profile()).Cluster(0xFFFFFF) != nil {
		t.Error("registry")
	}
}

// TestEnumSupportedRanges: a value inside a range member is a value of the
// enum, decided by the range's conformance; a named value wins over a
// range that also holds it. Mirrors matter.js
// packages/node/src/behavior/state/validation/conformance-compiler.ts:857-858
// (the member id first, then the range whose constraint holds the value).
func TestEnumSupportedRanges(t *testing.T) {
	t.Parallel()
	e := &spec.Enum{Name: "E", Bits: 8, Values: []spec.EnumValue{
		{Value: 0, Name: "Zero"},
		{Value: 130, Name: "Named", Conformance: schema.Conformance{Text: "X", Op: schema.ConfDisallowed}},
	}, Ranges: []spec.EnumRange{
		{Name: "Mfg", Min: 128, Max: 191},
		{Name: "Gone", Min: 200, Max: 210, Conformance: schema.Conformance{Text: "X", Op: schema.ConfDisallowed}},
	}}
	ctx := spec.Context(rvcrunmode.Definition(versiontest.Profile()), 0)
	for v, want := range map[uint64]bool{0: true, 127: false, 128: true, 191: true, 192: false, 130: false, 205: false} {
		if got := spec.EnumSupported(e, v, ctx); got != want {
			t.Errorf("EnumSupported(%d) = %v, want %v", v, got, want)
		}
	}
	if r := (spec.EnumRange{Min: 1, Max: 2}); r.Contains(0) || !r.Contains(1) || !r.Contains(2) || r.Contains(3) {
		t.Error("EnumRange.Contains bounds")
	}
}

// testCluster exercises every resolution rule: a mandatory, an optional, a
// feature-gated and a disallowed attribute; a mandatory and an optional
// request, a status-only one and their responses; events of each
// conformance; features in two choice groups, a dependent and a disallowed
// one.
var testCluster = &spec.Cluster{
	ID: 0xFFF1_FC01, Name: "Test", Revision: 3,
	Features: []spec.Feature{
		{Name: "AA", Title: "Alpha", Bit: 0, Conformance: schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "a", Num: 1, OrMore: true}, Args: []schema.Conformance{op(schema.ConfOptional)}}},
		{Name: "BB", Title: "Beta", Bit: 1, Conformance: schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "a", Num: 1, OrMore: true}, Args: []schema.Conformance{op(schema.ConfOptional)}}},
		{Name: "CC", Title: "Gamma", Bit: 2, Conformance: op(schema.ConfOptionalIf, name("AA"))},
		{Name: "DD", Title: "Delta", Bit: 3, Conformance: op(schema.ConfDisallowed)},
		{Name: "EE", Title: "Epsilon", Bit: 4, Conformance: schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "b", Num: 1}, Args: []schema.Conformance{op(schema.ConfOptional)}}},
		{Name: "FF", Title: "Zeta", Bit: 5, Conformance: schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "b", Num: 1}, Args: []schema.Conformance{op(schema.ConfOptional)}}},
	},
	Attributes: []spec.Attribute{
		{ID: 0, Name: "Mandatory", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: op(schema.ConfMandatory), Access: spec.Access{RW: spec.RWRead, Read: datatype.PrivilegeView}},
		{ID: 1, Name: "Optional", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: op(schema.ConfOptional), Access: spec.Access{RW: spec.RWReadWrite, Read: datatype.PrivilegeView, Write: datatype.PrivilegeManage}},
		{ID: 2, Name: "Gated", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: name("CC"), Quality: spec.Quality{Fixed: true}},
		{ID: 3, Name: "Disallowed", Conformance: op(schema.ConfDisallowed)},
	},
	Commands: []spec.Command{
		{ID: 0, Name: "Go", Direction: spec.Request, Response: "GoResponse", Conformance: op(schema.ConfMandatory), Access: spec.Access{Write: datatype.PrivilegeAdminister, Timed: true}},
		{ID: 1, Name: "GoResponse", Direction: spec.Response, Conformance: op(schema.ConfMandatory)},
		{ID: 2, Name: "Maybe", Direction: spec.Request, Response: "GoResponse", Conformance: op(schema.ConfOptional)},
		{ID: 3, Name: "Stop", Direction: spec.Request, Response: "status", Conformance: op(schema.ConfOptional)},
		{ID: 4, Name: "Never", Direction: spec.Request, Conformance: op(schema.ConfDisallowed)},
		{ID: 5, Name: "Unanswered", Direction: spec.Request, Response: "Missing", Conformance: op(schema.ConfOptional)},
	},
	Events: []spec.Event{
		{ID: 0, Name: "Always", Priority: spec.PriorityCritical, Conformance: op(schema.ConfMandatory)},
		{ID: 1, Name: "Sometimes", Priority: spec.PriorityDebug, Conformance: op(schema.ConfOptional)},
		{ID: 2, Name: "Gone", Conformance: op(schema.ConfDeprecated)},
	},
}
