// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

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

func TestNewResolvesElements(t *testing.T) {
	t.Parallel()
	inst, err := specserver.NewElements(testCluster, specserver.Selection{
		Features:   0b010101, // AA, CC, EE
		Attributes: []datatype.AttributeID{1},
		Commands:   []datatype.CommandID{2, 3, 5},
		Events:     []datatype.EventID{1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := inst.MatterDescribe().Attributes; !slices.Equal(got, []datatype.AttributeID{0, 1, 2}) {
		t.Errorf("attributes %v", got)
	}
	if got := inst.MatterDescribe().Reportable; !slices.Equal(got, []datatype.AttributeID{0, 1}) {
		t.Errorf("reportable %v (Gated is fixed)", got)
	}
	if got := inst.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{0, 2, 3, 5}) {
		t.Errorf("accepted %v", got)
	}
	if got := inst.MatterDescribe().GeneratedCommands; !slices.Equal(got, []datatype.CommandID{1}) {
		t.Errorf("generated %v", got)
	}
	if got := inst.MatterDescribe().Events; !slices.Equal(got, []datatype.EventID{0, 1}) {
		t.Errorf("events %v", got)
	}
	if !inst.Serves(2) || inst.Serves(3) || !inst.Accepts(0) || inst.Accepts(4) || !inst.Emits(1) || inst.Emits(2) {
		t.Error("membership")
	}
	if inst.MatterDescribe().ID != 0xFFF1_FC01 || inst.Revision() != 3 || inst.FeatureMap() != 0b010101 || inst.Definition() != testCluster {
		t.Error("identity")
	}
	if !inst.HasFeature(testFeature(1<<0)) || !inst.HasFeature(testFeature(1<<2)) || inst.HasFeature(testFeature(1<<1)) || inst.HasFeature(testFeature(1<<6)) {
		t.Error("HasFeature")
	}
	if inst.HasFeature(otherFeature(1 << 0)) {
		t.Error("HasFeature: another cluster's feature is selected")
	}
	if v, ok := inst.ReadGlobal(spec.AttrFeatureMap); !ok || v != uint32(0b010101) {
		t.Errorf("FeatureMap %v", v)
	}
	if v, ok := inst.ReadGlobal(spec.AttrClusterRevision); !ok || v != uint16(3) {
		t.Errorf("ClusterRevision %v", v)
	}
	if _, ok := inst.ReadGlobal(spec.AttrAttributeList); ok {
		t.Error("AttributeList is the dispatcher's")
	}
	if max(datatype.PrivilegeView, inst.MatterDescribe().ReadPrivilege[0]) != 1 || max(datatype.PrivilegeView, inst.MatterDescribe().ReadPrivilege[99]) != 1 {
		t.Error("read privilege")
	}
	if max(datatype.PrivilegeOperate, inst.MatterDescribe().WritePrivilege[1]) != 4 || max(datatype.PrivilegeOperate, inst.MatterDescribe().WritePrivilege[0]) != 3 || max(datatype.PrivilegeOperate, inst.MatterDescribe().WritePrivilege[99]) != 3 {
		t.Error("write privilege")
	}
	if max(datatype.PrivilegeOperate, inst.MatterDescribe().InvokePrivilege[0]) != 5 || max(datatype.PrivilegeOperate, inst.MatterDescribe().InvokePrivilege[2]) != 3 || max(datatype.PrivilegeOperate, inst.MatterDescribe().InvokePrivilege[99]) != 3 {
		t.Error("invoke privilege")
	}
	if !inst.IsTimed(0) || inst.IsTimed(2) || inst.IsTimed(99) {
		t.Error("timed")
	}
	if inst.EventPriority(0) != contract.EventPriorityCritical || inst.EventPriority(1) != contract.EventPriorityDebug ||
		inst.EventPriority(99) != contract.EventPriorityInfo {
		t.Error("event priority")
	}
	if inst.Context().Supported("BB") || !inst.Context().Supported("AA") {
		t.Error("context")
	}
}

func TestNewRejects(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		def  *spec.Cluster
		opts specserver.Selection
		want error
	}{
		{"nil definition", nil, specserver.Selection{}, specserver.ErrNoDefinition},
		{"feature selection", testCluster, specserver.Selection{Features: 0b010000}, spec.ErrFeatureSelection},
		{"unknown attribute", testCluster, specserver.Selection{Features: 0b010001, Attributes: []datatype.AttributeID{9}}, specserver.ErrUnknownElement},
		{"disallowed attribute", testCluster, specserver.Selection{Features: 0b010001, Attributes: []datatype.AttributeID{3}}, specserver.ErrDisallowed},
		{"unknown command", testCluster, specserver.Selection{Features: 0b010001, Commands: []datatype.CommandID{9}}, specserver.ErrUnknownElement},
		{"response as accepted", testCluster, specserver.Selection{Features: 0b010001, Commands: []datatype.CommandID{1}}, specserver.ErrUnknownElement},
		{"disallowed command", testCluster, specserver.Selection{Features: 0b010001, Commands: []datatype.CommandID{4}}, specserver.ErrDisallowed},
		{"unknown event", testCluster, specserver.Selection{Features: 0b010001, Events: []datatype.EventID{9}}, specserver.ErrUnknownElement},
		{"disallowed event", testCluster, specserver.Selection{Features: 0b010001, Events: []datatype.EventID{2}}, specserver.ErrDisallowed},
	}
	for _, tc := range cases {
		if _, err := specserver.NewElements(tc.def, tc.opts); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestGeneratedPump resolves the generated PumpConfigurationAndControl
// definition: "O.a+" over the five control features, "<feature>, [AUTO]"
// limit pairs and the feature-gated enum values.
func TestGeneratedPump(t *testing.T) {
	t.Parallel()
	if _, err := specserver.NewElements(pumpdef.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(pumpdef.FeatureAutomatic)}); !errors.Is(err, spec.ErrFeatureSelection) {
		t.Errorf("no control feature: %v", err)
	}
	inst, err := specserver.NewElements(pumpdef.Definition(versiontest.Profile()), specserver.Selection{
		Features:   uint32(pumpdef.FeatureConstantFlow | pumpdef.FeatureAutomatic),
		Attributes: []datatype.AttributeID{pumpdef.AttrMinConstSpeed, pumpdef.AttrMaxConstSpeed},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []datatype.AttributeID{pumpdef.AttrMinConstFlow, pumpdef.AttrMinConstSpeed} {
		if !inst.Serves(id) {
			t.Errorf("0x%04X not served", id)
		}
	}
	if inst.Serves(pumpdef.AttrMinConstPressure) || inst.Serves(pumpdef.AttrAlarmMask) {
		t.Error("an undeclared or deprecated attribute is served")
	}
	if inst.EnumSupported(pumpdef.OperationModeEnumDef(versiontest.Profile()), uint64(pumpdef.OperationModeMinimum)) {
		t.Error("Minimum needs SPD")
	}
	if !inst.EnumSupported(pumpdef.ControlModeEnumDef(versiontest.Profile()), uint64(pumpdef.ControlModeAutomatic)) ||
		inst.EnumSupported(pumpdef.ControlModeEnumDef(versiontest.Profile()), 4) {
		t.Error("ControlMode membership")
	}
	if inst.EventPriority(pumpdef.EventDryRunning) != contract.EventPriorityCritical {
		t.Error("DryRunning is critical")
	}
}

// testFeature is testCluster's Feature type, as a generated package states
// one ([spec.FeatureBit]); otherFeature is another cluster's.
type (
	testFeature  uint32
	otherFeature uint32
)

func (f testFeature) FeatureMask() uint32               { return uint32(f) }
func (testFeature) FeatureCluster() datatype.ClusterID  { return testCluster.ID }
func (f otherFeature) FeatureMask() uint32              { return uint32(f) }
func (otherFeature) FeatureCluster() datatype.ClusterID { return 0xFFF1_FC02 }
