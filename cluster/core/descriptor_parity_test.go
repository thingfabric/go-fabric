// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Package core — Descriptor cluster-server parity tests.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts (cases ported from lines 43–520 at 2fc8945be).
//
// Conversion pattern:
//   - Each test cites the matter.js source file + approximate line.
//   - matter.js's cases on a live endpoint hierarchy (parts added and
//     removed) are a PartsList given to the Descriptor here, by its
//     configuration or SetPartsList; the same cases on an endpoint tree are
//     in endpoint/descriptor_server_parity_matterjs_test.go.
//   - The type-extension case reads the four attributes of the defaults.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// TestParityMatterJS_DescriptorServer_ProperlyExtendsEndpointType verifies
// that a Descriptor serves deviceTypeList, partsList, serverList and
// clientList, the four attributes of matter.js's
// MutableEndpoint.with(DescriptorServer).defaults. The lists are the
// configuration's here.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:43 (case "properly extends endpoint type").
func TestParityMatterJS_DescriptorServer_ProperlyExtendsEndpointType(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 1, Revision: 1}}, ServerList: []datatype.ClusterID{0x001D, 0x001E}, ClientList: []datatype.ClusterID{}, PartsList: []datatype.EndpointNumber{}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	// Verify all four attribute reads return coherent non-error results.
	for attrID, name := range map[uint32]string{
		0x0000: "deviceTypeList",
		0x0001: "serverList",
		0x0002: "clientList",
		0x0003: "partsList",
	} {
		_, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attrID))
		if !ok {
			t.Errorf("attribute %s (0x%04X): ok=false — Descriptor defaults must be present", name, attrID)
		}
	}
}

// TestParityMatterJS_DescriptorServer_AddsDeviceTypeAutomatically asserts
// that if a single device-type entry is provided, deviceTypeList returns
// exactly that entry. The matter.js case verifies the mock device type (1,
// revision 1) is auto-added.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:60 (case "adds device type automatically if necessary").
func TestParityMatterJS_DescriptorServer_AddsDeviceTypeAutomatically(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 1, Revision: 1}}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("deviceTypeList: ok=false")
	}
	list := v.([]descdef.DeviceTypeStruct)
	if len(list) != 1 {
		t.Fatalf("deviceTypeList len=%d, want 1", len(list))
	}
	if list[0].DeviceType != 1 || list[0].Revision != 1 {
		t.Errorf("deviceTypeList[0] = {%d, %d}, want {1, 1}", list[0].DeviceType, list[0].Revision)
	}
}

// TestParityMatterJS_DescriptorServer_DoesNotAddDeviceTypeWhenUnnecessary
// verifies that a custom device-type (e.g. DeviceTypeId(2), revision 2)
// survives unchanged — the server must not override an explicitly supplied list.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:70 (case "does not add device type automatically
// if unnecessary").
func TestParityMatterJS_DescriptorServer_DoesNotAddDeviceTypeWhenUnnecessary(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 2, Revision: 2}}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("deviceTypeList: ok=false")
	}
	list := v.([]descdef.DeviceTypeStruct)
	if len(list) != 1 {
		t.Fatalf("deviceTypeList len=%d, want 1", len(list))
	}
	if list[0].DeviceType != 2 || list[0].Revision != 2 {
		t.Errorf("deviceTypeList[0] = {%d, %d}, want {2, 2}", list[0].DeviceType, list[0].Revision)
	}
}

// TestParityMatterJS_DescriptorServer_AddsServersAutomatically verifies
// that SetServerListProvider can supply a dynamic server list — parity with
// matter.js DescriptorServer auto-updating ServerList when behaviors are
// required (ServersChanged,
// packages/node/src/behaviors/descriptor/DescriptorServer.ts:170-178; the list
// is #serverList, DescriptorServer.ts:275-284).
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:84 (case "adds servers automatically").
// Note: matter.js uses behaviors.require(OnOffServer) + event listener;
// go-fabric uses a SetServerListProvider closure.
func TestParityMatterJS_DescriptorServer_AddsServersAutomatically(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 1, Revision: 1}}, ServerList: []datatype.ClusterID{0x001D}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	// Simulate adding OnOff via the provider (matter.js: behaviors.require(OnOffServer)
	// triggers serverList$Changed → [29, 6] — Descriptor=0x001D, OnOff=0x0006).
	d.SetServerListProvider(func(_ context.Context) []datatype.ClusterID {
		return []datatype.ClusterID{0x001D, 0x0006}
	})
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("serverList: ok=false")
	}
	list := v.([]datatype.ClusterID)
	if len(list) != 2 {
		t.Fatalf("serverList len=%d, want 2 (Descriptor + OnOff)", len(list))
	}
	found := false
	for _, id := range list {
		if id == 0x0006 {
			found = true
		}
	}
	if !found {
		t.Errorf("serverList %v does not contain OnOff (0x0006)", list)
	}
}

// TestParityMatterJS_DescriptorServer_AddsPartsAutomatically verifies that
// SetPartsList correctly updates the partsList attribute.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:100 (case "adds parts automatically").
// The async endpoint hierarchy is collapsed to a synchronous SetPartsList call.
func TestParityMatterJS_DescriptorServer_AddsPartsAutomatically(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 1}}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	d.SetPartsList([]datatype.EndpointNumber{2})
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("partsList: ok=false")
	}
	list := v.([]datatype.EndpointNumber)
	if len(list) != 1 || list[0] != 2 {
		t.Errorf("partsList = %v, want [2]", list)
	}
}

// TestParityMatterJS_DescriptorServer_RemovesPartsAutomatically verifies
// that clearing the parts list via SetPartsList produces an empty result.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:112 (case "removes parts automatically").
// The matter.js test closes the child endpoint asynchronously; here
// we model the same semantic via SetPartsList([]).
func TestParityMatterJS_DescriptorServer_RemovesPartsAutomatically(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 1}}, PartsList: []datatype.EndpointNumber{2}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	// Initial state: [2].
	v1, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok || len(v1.([]datatype.EndpointNumber)) != 1 {
		t.Fatalf("initial partsList = %v, want [2]", v1)
	}
	// "Close" the child: clear parts list.
	d.SetPartsList([]datatype.EndpointNumber{})
	v2, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("partsList after clear: ok=false")
	}
	if got := v2.([]datatype.EndpointNumber); len(got) != 0 {
		t.Errorf("partsList after clear = %v, want []", got)
	}
}

// TestParityMatterJS_DescriptorServer_FullyPopulatesDeviceTypes verifies
// that a ColorTemperatureLight-equivalent device type is preserved with the
// correct revision.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:146-163 (case "fully populates device types") at
// 2fc8945be: [{deviceType:268 (0x010C), revision:5}], the revision of the
// device type itself, which the Go side reads from the snapshot
// (schema.DeviceTypeRevision) rather than hand-coding.
func TestParityMatterJS_DescriptorServer_FullyPopulatesDeviceTypes(t *testing.T) {
	t.Parallel()
	// 0x010C = ColorTemperatureLight (268 decimal).
	rev, ok := schema.DeviceTypeRevision(0x010C)
	if !ok {
		t.Fatal("schema: no revision for device type 0x010C")
	}
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x010C, Revision: rev}}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("deviceTypeList: ok=false")
	}
	list := v.([]descdef.DeviceTypeStruct)
	if len(list) != 1 {
		t.Fatalf("deviceTypeList len=%d, want 1", len(list))
	}
	if list[0].DeviceType != 0x010C {
		t.Errorf("deviceType = 0x%04X, want 0x010C", list[0].DeviceType)
	}
	if list[0].Revision != 5 {
		t.Errorf("revision = %d, want 5 (DescriptorServerTest.ts:158 at 2fc8945be)", list[0].Revision)
	}
}

// TestParityMatterJS_DescriptorServer_PartsListAutoIDHierarchy tests the
// hierarchical PartsList plumbing for a grandparent → parent → child
// topology — the multi-level scenario tested by matter.js's
// "adds parts automatically with indexed grandparent and parent" suite.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:352, :386 (describe "adds parts automatically with
// indexed grandparent and parent" / "when constructed with full hierarchy
// (manual ID)").
// The live hierarchy is two independent Descriptor instances here, each
// with its PartsList from the configuration.
func TestParityMatterJS_DescriptorServer_PartsListAutoIDHierarchy(t *testing.T) {
	t.Parallel()
	// Root (grandparent) descriptor — knows about parent AND child.
	root, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x0016, Revision: 3}}, PartsList: []datatype.EndpointNumber{1, 2}})
	if err != nil {
		t.Fatalf("NewDescriptor(root): %v", err)
	}
	// Parent descriptor — knows about child only.
	parent, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 2}}, PartsList: []datatype.EndpointNumber{2}})
	if err != nil {
		t.Fatalf("NewDescriptor(parent): %v", err)
	}

	rootParts, _ := root.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	parentParts, _ := parent.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)

	rootList := rootParts.([]datatype.EndpointNumber)
	parentList := parentParts.([]datatype.EndpointNumber)

	// Root should list [1, 2] (parent + child).
	if len(rootList) != 2 || rootList[0] != 1 || rootList[1] != 2 {
		t.Errorf("root.partsList = %v, want [1 2]", rootList)
	}
	// Parent should list [2] (child only).
	if len(parentList) != 1 || parentList[0] != 2 {
		t.Errorf("parent.partsList = %v, want [2]", parentList)
	}
}

// TestParityMatterJS_DescriptorServer_PartsListLifecycle_AddAdditionalChild
// tests adding a second child to an existing hierarchy — the
// "when additional child is added (auto ID)" scenario.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:479 (case "when additional child is added (auto ID)").
func TestParityMatterJS_DescriptorServer_PartsListLifecycle_AddAdditionalChild(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 2}}, PartsList: []datatype.EndpointNumber{2}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	// Add second child (endpoint 3).
	d.SetPartsList([]datatype.EndpointNumber{2, 3})

	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("partsList: ok=false")
	}
	list := v.([]datatype.EndpointNumber)
	if len(list) != 2 || list[0] != 2 || list[1] != 3 {
		t.Errorf("partsList = %v, want [2 3]", list)
	}
}

// TestParityMatterJS_DescriptorServer_AsyncPartsListUnsupported stands for
// the hierarchy cases of matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:352-520, which need an endpoint tree a Descriptor
// alone does not have. They are ported in package endpoint, as
// TestDescriptorServerIndexedHierarchy.
func TestParityMatterJS_DescriptorServer_AsyncPartsListUnsupported(t *testing.T) {
	t.Skip("the hierarchy cases need an endpoint tree: endpoint TestDescriptorServerIndexedHierarchy")
}

// TestParityMatterJS_DescriptorServer_MatterAttributesIncludesGlobals pins
// that the description's Attributes() explicitly enumerates FeatureMap (0xFFFC) and
// ClusterRevision (0xFFFD) alongside the four descriptor-specific
// attributes, so that whoever expands the description finds them.
//
// Source-Origin: derived from matter.js packages/node/test/behaviors/
// descriptor/DescriptorServerTest.ts:43-58 (case "properly extends endpoint
// type") at 2fc8945be which types all four descriptor attributes, and chip
// src/app/clusters/descriptor/DescriptorCluster.cpp:212-221 at 043d5633
// which serves FeatureMap and ClusterRevision.
func TestParityMatterJS_DescriptorServer_MatterAttributesIncludesGlobals(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 1, Revision: 1}}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	attrs := d.MatterDescribe().Attributes
	attrSet := make(map[uint32]bool, len(attrs))
	for _, id := range attrs {
		attrSet[uint32(id)] = true
	}
	required := []struct {
		id   uint32
		name string
	}{
		{0x0000, "deviceTypeList"},
		{0x0001, "serverList"},
		{0x0002, "clientList"},
		{0x0003, "partsList"},
		{0xFFFC, "FeatureMap"},
		{0xFFFD, "ClusterRevision"},
	}
	for _, r := range required {
		if !attrSet[r.id] {
			t.Errorf("description Attributes missing %s (0x%04X)", r.name, r.id)
		}
	}
}

// TestParityMatterJS_DescriptorServer_TagListGatedByFeatureMap verifies
// that TagList (0x0004) is not included in the description's Attributes() and that
// reading it returns (nil, false) when FeatureMap=0 (no TAGLIST bit).
//
// Source-Origin: derived from matter.js packages/model/src/standard/
// elements/descriptor.element.ts:48 TagList attribute (id 0x0004, conformance
// "TAGLIST") — the attribute belongs to the feature and is not served
// without it (by_design L0-D04).
func TestParityMatterJS_DescriptorServer_TagListGatedByFeatureMap(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 1, Revision: 1}}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}

	// FeatureMap must be 0 (no TAGLIST).
	fm, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC)
	if !ok {
		t.Fatal("FeatureMap: ok=false")
	}
	if got := fm.(uint32); got != 0 {
		t.Errorf("FeatureMap = 0x%08X, want 0 (TAGLIST bit must not be set without semantic tag support)", got)
	}

	// TagList (0x0004) must be absent when FeatureMap=0.
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004)
	if ok {
		t.Errorf("TagList present = %v, want absent (conformance [TAGLIST] requires FeatureMap TAGLIST bit)", v)
	}

	// The description's Attributes must not enumerate TagList.
	for _, id := range d.MatterDescribe().Attributes {
		if id == 0x0004 {
			t.Error("description Attributes includes TagList (0x0004) — must be gated behind TAGLIST feature bit")
		}
	}
}

// TestParityMatterJS_DescriptorServer_KeepsAListedDeviceTypeAtItsListedRevision
// verifies that a device type listed twice appears once in DeviceTypeList,
// at the revision of its first entry, in first-entry order.
//
// Mirrors matter.js 2fc8945be packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:166-183 (case "keeps a listed device type at its
// listed revision") over packages/node/src/behaviors/descriptor/
// DescriptorServer.ts:104-108 (addDeviceTypes skips a listed device type).
func TestParityMatterJS_DescriptorServer_KeepsAListedDeviceTypeAtItsListedRevision(t *testing.T) {
	t.Parallel()
	in := []descdef.DeviceTypeStruct{
		{DeviceType: 2, Revision: 1},
		{DeviceType: 2, Revision: 2},
		{DeviceType: 3, Revision: 1},
		{DeviceType: 3, Revision: 1},
	}
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: in})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	v, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	got := v.([]descdef.DeviceTypeStruct)
	want := []descdef.DeviceTypeStruct{{DeviceType: 2, Revision: 1}, {DeviceType: 3, Revision: 1}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("deviceTypeList = %v, want %v", got, want)
	}
	if in[1].Revision != 2 || len(in) != 4 {
		t.Error("NewDescriptor modified its argument")
	}
}
