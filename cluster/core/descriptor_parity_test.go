// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Package core — Descriptor cluster-server parity tests.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts (cases ported from lines 43–520 at effbe2151).
//
// Conversion pattern:
//   - Each test cites the matter.js source file + approximate line.
//   - Async endpoint-lifecycle tests (adds parts automatically, removes
//     parts automatically) require the MockServerNode / MockEndpoint
//     infrastructure that has no direct Go equivalent in go-fabric's
//     unit-test layer; those are marked t.Skip with a future-gap note.
//   - Type-extension tests use interface assertions instead of TS satisfies.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// TestParityMatterJS_DescriptorServer_ProperlyExtendsEndpointType verifies
// that NewDescriptor produces defaults with deviceTypeList, partsList,
// serverList, and clientList — structural parity with matter.js's
// MutableEndpoint.with(DescriptorServer).defaults shape.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:43 (case "properly extends endpoint type").
func TestParityMatterJS_DescriptorServer_ProperlyExtendsEndpointType(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 1, Revision: 1}}, ServerList: []datatype.ClusterID{0x001D, 0x001E}, ClientList: []datatype.ClusterID{}, PartsList: []datatype.EndpointNumber{}})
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
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 1, Revision: 1}}})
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
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 2, Revision: 2}}})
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
// required (packages/node/src/behaviors/descriptor/DescriptorServer.ts:241-250).
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:84 (case "adds servers automatically").
// Note: matter.js uses behaviors.require(OnOffServer) + event listener;
// go-fabric uses SetServerListProvider closure (Bug K fix).
func TestParityMatterJS_DescriptorServer_AddsServersAutomatically(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 1, Revision: 1}}, ServerList: []datatype.ClusterID{0x001D}})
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
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 1}}})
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
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 1}}, PartsList: []datatype.EndpointNumber{2}})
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
// DescriptorServerTest.ts:146-158 (case "fully populates device types") at
// effbe2151: [{deviceType:268 (0x010C), revision:5}], the revision of the
// device type itself, which the Go side reads from the snapshot
// (schema.DeviceTypeRevision) rather than hand-coding.
func TestParityMatterJS_DescriptorServer_FullyPopulatesDeviceTypes(t *testing.T) {
	t.Parallel()
	// 0x010C = ColorTemperatureLight (268 decimal).
	rev, ok := schema.DeviceTypeRevision(0x010C)
	if !ok {
		t.Fatal("schema: no revision for device type 0x010C")
	}
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x010C, Revision: rev}}})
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
		t.Errorf("revision = %d, want 5 (DescriptorServerTest.ts:158 at effbe2151)", list[0].Revision)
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
// The async MockServerNode construction is collapsed to synchronous
// SetPartsList calls on two independent Descriptor instances.
func TestParityMatterJS_DescriptorServer_PartsListAutoIDHierarchy(t *testing.T) {
	t.Parallel()
	// Root (grandparent) descriptor — knows about parent AND child.
	root, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x0016, Revision: 3}}, PartsList: []datatype.EndpointNumber{1, 2}})
	if err != nil {
		t.Fatalf("NewDescriptor(root): %v", err)
	}
	// Parent descriptor — knows about child only.
	parent, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 2}}, PartsList: []datatype.EndpointNumber{2}})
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
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 2}}, PartsList: []datatype.EndpointNumber{2}})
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

// TestParityMatterJS_DescriptorServer_AsyncPartsListUnsupported records that
// fully async endpoint-lifecycle tests (matter.js MockServerNode, async add/
// close semantics) require a live endpoint registry that does not exist in
// go-fabric's unit-test layer. They are covered at the integration level
// instead.
//
// Mirrors matter.js packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:352-520 (async hierarchy construction variants).
func TestParityMatterJS_DescriptorServer_AsyncPartsListUnsupported(t *testing.T) {
	t.Skip("FixMe: go-fabric gap — async MockServerNode lifecycle has no unit-test equivalent; covered by integration tests")
}

// TestParityMatterJS_DescriptorServer_MatterAttributesIncludesGlobals pins
// that the description's Attributes() explicitly enumerates FeatureMap (0xFFFC) and
// ClusterRevision (0xFFFD) alongside the four descriptor-specific
// attributes. This is the regression guard for the wildcard-Subscribe
// path: Apple Home and chip-tool both perform wildcard Subscribe on the Descriptor
// cluster; if the global attribute IDs are missing from the the description's Attributes
// list the dispatcher's wildcard expansion may omit them and Apple logs
// "could not find cached attribute values" for EP14/EP28
// Descriptor.FeatureMap / ClusterRevision.
//
// Source-Origin: derived from matter.js packages/node/test/behaviors/
// descriptor/DescriptorServerTest.ts:43-58 (case "properly extends endpoint
// type") at effbe2151 which types all four descriptor attributes, and chip
// src/app/clusters/descriptor/DescriptorCluster.cpp:212-221 at 043d5633
// which serves FeatureMap and ClusterRevision.
func TestParityMatterJS_DescriptorServer_MatterAttributesIncludesGlobals(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 1, Revision: 1}}})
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
			t.Errorf("description Attributes missing %s (0x%04X) — L2-D06 regression guard", r.name, r.id)
		}
	}
}

// TestParityMatterJS_DescriptorServer_TagListGatedByFeatureMap verifies
// that TagList (0x0004) is not included in the description's Attributes() and that
// reading it returns (nil, false) when FeatureMap=0 (no TAGLIST bit).
// Advertising TagList without the TAGLIST feature bit causes Apple's iOS
// Matter SDK to reject the whole Descriptor cluster (Apple's `semtag`
// struct schema is not yet shipped) and HAP build fails with
// HAPErrorDomain Code=14.
//
// Source-Origin: derived from matter.js packages/model/src/standard/
// elements/descriptor.element.ts TagList attribute (id 0x0004, conformance
// "[TAGLIST]") — conformance requires the TAGLIST feature bit to be
// advertised before the attribute is served.
func TestParityMatterJS_DescriptorServer_TagListGatedByFeatureMap(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 1, Revision: 1}}})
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
// Mirrors matter.js effbe2151 packages/node/test/behaviors/descriptor/
// DescriptorServerTest.ts:166-182 (case "keeps a listed device type at its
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
	d, err := core.NewDescriptor(core.DescriptorConfig{DeviceTypes: in})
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
