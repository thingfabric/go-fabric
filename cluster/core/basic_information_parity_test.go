// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package core — BasicInformation cluster-server parity tests against
// matter.js. The invariants below are read from:
//   - packages/model/src/standard/elements/basic-information.element.ts
//   - packages/node/src/behaviors/basic-information/BasicInformationServer.ts
//   - packages/model/src/common/Specification.ts (DATA_MODEL_REVISION,
//     SPECIFICATION_VERSION)
//
// The ports of matter.js's own tests in
// packages/node/test/behaviors/basic-information/ are in
// basic_information_validators_parity_matterjs_test.go,
// capability_minima_parity_matterjs_test.go,
// configuration_version_parity_matterjs_test.go and, for
// StoredNodeLabelTest.ts, node/stored_node_label_parity_matterjs_test.go;
// basic_information_test.go has the remaining cases.

package core_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	matterparity "thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/tlv"
)

// TestParityMatterJS_BasicInfoServer_ClusterID pins 0x0028.
//
// Mirrors matter.js packages/model/src/standard/elements/
// basic-information.element.ts:19 (id: 0x0028).
func TestParityMatterJS_BasicInfoServer_ClusterID(t *testing.T) {
	t.Parallel()
	b := newValidBasicInfo(t)
	const wantID datatype.ClusterID = 0x0028
	if got := b.MatterDescribe().ID; got != wantID {
		t.Errorf("ClusterID = 0x%04X, want 0x%04X", got, wantID)
	}
}

// TestParityMatterJS_BasicInfoServer_ClusterRevision6 pins revision 6.
//
// Mirrors matter.js packages/model/src/standard/elements/
// basic-information.element.ts:20 (ClusterRevision default: 6).
func TestParityMatterJS_BasicInfoServer_ClusterRevision6(t *testing.T) {
	t.Parallel()
	b := newValidBasicInfo(t)
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if got := v.(uint16); got != 6 {
		t.Errorf("ClusterRevision = %d, want 6 (matter.js HEAD basic-information.element.ts:20)", got)
	}
}

// TestParityMatterJS_BasicInfoServer_DataModelRevision21 pins the
// DATA_MODEL_REVISION constant from matter.js.
//
// Mirrors matter.js packages/model/src/common/Specification.ts:118
// (`DATA_MODEL_REVISION = 21`), which belongs to the SPECIFICATION_VERSION
// of :113.
func TestParityMatterJS_BasicInfoServer_DataModelRevision21(t *testing.T) {
	t.Parallel()
	cfg := validBasicInfoConfig()
	cfg.DataModelRevision = 0 // trigger the default
	b, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("DataModelRevision: ok=false")
	}
	if got := v.(uint16); got != 21 {
		t.Errorf("DataModelRevision = %d, want 21 (matter.js Specification.ts DATA_MODEL_REVISION)", got)
	}
}

// TestParityMatterJS_BasicInfoServer_SpecificationVersion pins the
// Matter specification version constant.
//
// Mirrors matter.js packages/model/src/common/Specification.ts
// SPECIFICATION_VERSION constant (0x01060100 = Matter 1.6.1.0).
// cluster.SpecificationVersion holds the go-fabric constant; the
// test asserts that MatterRead answers it.
func TestParityMatterJS_BasicInfoServer_SpecificationVersion(t *testing.T) {
	t.Parallel()
	b := newValidBasicInfo(t)
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0015)
	if !ok {
		t.Fatal("SpecificationVersion: ok=false")
	}
	if got := v.(uint32); got != cluster.SpecificationVersion {
		t.Errorf("SpecificationVersion = 0x%08X, want 0x%08X (matter.js HEAD)", got, cluster.SpecificationVersion)
	}
}

// TestParityMatterJS_AdvertisedRevisionsMatchSnapshot holds the three
// node-wide revisions this module advertises to the values the embedded
// matter.js snapshot (parity/schema.json "matter" header, extracted from
// packages/model/src/common/Specification.ts) records: SPECIFICATION_VERSION
// (BasicInformation.SpecificationVersion), DATA_MODEL_REVISION (the
// BasicInformation.DataModelRevision default) and INTERACTION_MODEL_REVISION
// (tag 0xFF on every IM message). A snapshot refresh that moves any of them
// fails here instead of shipping a node that claims the old revision.
func TestParityMatterJS_AdvertisedRevisionsMatchSnapshot(t *testing.T) {
	t.Parallel()
	var snap struct {
		Matter struct {
			Revision                 string `json:"revision"`
			SpecificationVersion     uint32 `json:"specificationVersion"`
			InteractionModelRevision uint8  `json:"interactionModelRevision"`
			DataModelRevision        uint16 `json:"dataModelRevision"`
		} `json:"matter"`
	}
	if err := json.Unmarshal(matterparity.SchemaJSON(), &snap); err != nil {
		t.Fatalf("unmarshal parity/schema.json: %v", err)
	}
	want := snap.Matter
	if want.SpecificationVersion == 0 || want.DataModelRevision == 0 || want.InteractionModelRevision == 0 {
		t.Fatalf("parity/schema.json matter header incomplete: %+v", want)
	}
	if cluster.SpecificationVersion != want.SpecificationVersion {
		t.Errorf("cluster.SpecificationVersion = 0x%08X, matter.js %s snapshot = 0x%08X",
			cluster.SpecificationVersion, want.Revision, want.SpecificationVersion)
	}
	if im.MatterInteractionModelRevision != want.InteractionModelRevision {
		t.Errorf("im.MatterInteractionModelRevision = %d, matter.js %s snapshot = %d",
			im.MatterInteractionModelRevision, want.Revision, want.InteractionModelRevision)
	}
	cfg := validBasicInfoConfig()
	cfg.DataModelRevision = 0 // the default under test
	b, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("DataModelRevision: ok=false")
	}
	if got := v.(uint16); got != want.DataModelRevision {
		t.Errorf("default DataModelRevision = %d, matter.js %s snapshot = %d", got, want.Revision, want.DataModelRevision)
	}
}

// TestParityMatterJS_BasicInfoServer_MaxPathsPerInvoke10 pins the
// DEFAULT_MAX_PATHS_PER_INVOKE constant from matter.js HEAD.
//
// Mirrors matter.js packages/types/src/protocol/definitions/
// interaction.ts:13 (`DEFAULT_MAX_PATHS_PER_INVOKE = 10`).
func TestParityMatterJS_BasicInfoServer_MaxPathsPerInvoke10(t *testing.T) {
	t.Parallel()
	cfg := validBasicInfoConfig()
	cfg.MaxPathsPerInvoke = 0 // trigger the default
	b, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0016)
	if !ok {
		t.Fatal("MaxPathsPerInvoke: ok=false")
	}
	if got := v.(uint16); got != 10 {
		t.Errorf("MaxPathsPerInvoke = %d, want 10 (matter.js DEFAULT_MAX_PATHS_PER_INVOKE)", got)
	}
}

// TestParityMatterJS_BasicInfoServer_CapabilityMinimaFloorAt3 is a targeted
// parity assertion for the CapabilityMinima floor at the Matter spec
// minimum of 3 — the same value matter.js HEAD ships as the default.
//
// Mirrors matter.js packages/model/src/standard/elements/
// basic-information.element.ts:165-170:
//   - CaseSessionsPerFabric: default 3, constraint "3 to 10000"
//   - SubscriptionsPerFabric: default 3, constraint "3 to 10000"
//
// A configuration of zero values is raised to the floor.
func TestParityMatterJS_BasicInfoServer_CapabilityMinimaFloorAt3(t *testing.T) {
	t.Parallel()
	cfg := validBasicInfoConfig()
	cfg.CapabilityMinima = core.CapabilityMinimaStruct{} // zero → should floor to 3
	b, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0013)
	if !ok {
		t.Fatal("CapabilityMinima: ok=false")
	}
	got := v.(core.CapabilityMinimaStruct)
	if got.CaseSessionsPerFabric < 3 {
		t.Errorf("CaseSessionsPerFabric = %d, want ≥ 3 (matter.js default 3)", got.CaseSessionsPerFabric)
	}
	if got.SubscriptionsPerFabric < 3 {
		t.Errorf("SubscriptionsPerFabric = %d, want ≥ 3 (matter.js default 3)", got.SubscriptionsPerFabric)
	}
}

// TestParityMatterJS_BasicInfoServer_ReachableAlwaysTrue pins the Reachable
// attribute on the Root endpoint: this module serves it as the constant
// true, because a node that answers is reachable.
//
// matter.js differs: the attribute "Reachable" (0x0011,
// basic-information.element.ts:82) is optional, and the server's
// initialize (BasicInformationServer.ts:41-119) sets no value for it; it only
// reports the changes of a value the application states
// (reachable$Changed, BasicInformationServer.ts:97-116).
func TestParityMatterJS_BasicInfoServer_ReachableAlwaysTrue(t *testing.T) {
	t.Parallel()
	b := newValidBasicInfo(t)
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0011)
	if !ok {
		t.Fatal("Reachable: ok=false — must be served on the root endpoint")
	}
	if got, ok := v.(bool); !ok || !got {
		t.Errorf("Reachable = %v, want true (constant on the root endpoint)", v)
	}
}

// TestBasicInformationRootReachableTrue verifies that the Root-endpoint
// BasicInformation cluster reports Reachable (0x0011) as true, this
// module's constant (matter.js's BasicInformationServer.ts:41-119 sets no
// value for the optional attribute).
func TestBasicInformationRootReachableTrue(t *testing.T) {
	t.Parallel()
	b := newValidBasicInfo(t)
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0011)
	if !ok {
		t.Fatal("Reachable attribute (0x0011) not present on Root BasicInformation")
	}
	got, isBool := v.(bool)
	if !isBool {
		t.Fatalf("Reachable = %T(%v), want bool", v, v)
	}
	if !got {
		t.Error("Reachable = false, want true — Root endpoint must always report reachable")
	}
}

// TestParityMatterJS_BasicInfoServer_LocationDefaultsToXX pins that
// Location is served without a configured one. matter.js's model gives
// Location the default "XX",
// which stands for no particular region (§11.1.5.7).
//
// Mirrors matter.js packages/model/src/standard/elements/
// basic-information.element.ts:40-41 at effbe2151 (constraint "2",
// default "XX").
// The value "XX" is pinned by TestBasicInfo_DefaultLocation in
// basic_information_test.go.
func TestParityMatterJS_BasicInfoServer_LocationDefaultsToXX(t *testing.T) {
	t.Parallel()
	cfg := validBasicInfoConfig()
	cfg.Location = "" // trigger default
	b, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0006)
	if !ok {
		t.Fatal("Location: ok=false — must always be present (mandatory attribute)")
	}
	if v == nil {
		t.Fatal("Location: nil value — mandatory attribute must not be nil")
	}
	// The concrete type is tlv.BoundedString (from basic_information_test.go
	// TestBasicInfo_DefaultLocation). Here we assert the attribute is readable
	// and non-nil; the "XX" string value is pinned by the companion test.
}

// TestParityMatterJS_BasicInfoServer_HardwareVersionStringFallback asserts
// that an empty HardwareVersionStr config field still yields a value.
//
// matter.js fills the string from the decimal HardwareVersion
// (BasicInformationServer.ts:70); the constraint is "1 to 64"
// (basic-information.element.ts:46-49).
func TestParityMatterJS_BasicInfoServer_HardwareVersionStringFallback(t *testing.T) {
	t.Parallel()
	cfg := validBasicInfoConfig()
	cfg.HardwareVersionStr = "" // trigger fallback
	b, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0008)
	if !ok {
		t.Fatal("HardwareVersionString: ok=false")
	}
	// Only the presence of a value is asserted here; the value is pinned by
	// TestParityMatterJS_BasicInfoServer_InitializeDefaults.
	if v == nil {
		t.Error("HardwareVersionString is nil — constraint min=1 violated")
	}
}

// TestParityMatterJS_BasicInfoServer_SoftwareVersionStringFallback asserts
// that an empty SoftwareVersionStr config field defaults to the decimal
// rendering of the numeric SoftwareVersion, so the two attributes always
// describe the same release.
//
// Mirrors matter.js packages/node/src/behaviors/basic-information/
// BasicInformationServer.ts:71
// `setDefault("softwareVersionString", state.softwareVersion.toString())`
// and the packages/model/src/standard/elements/
// basic-information.element.ts:55-56 SoftwareVersionString constraint
// "1 to 64" (satisfied because even 0 renders as one byte).
func TestParityMatterJS_BasicInfoServer_SoftwareVersionStringFallback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		numeric  uint32
		wantStr  string
		wanteNum uint32
	}{
		// matter.js dev default: softwareVersion 0 → string "0".
		{name: "zero numeric", numeric: 0, wantStr: "0", wanteNum: 0},
		{name: "release numeric", numeric: 42, wantStr: "42", wanteNum: 42},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := validBasicInfoConfig()
			cfg.SoftwareVersion = tc.numeric
			cfg.SoftwareVersionStr = "" // trigger fallback
			b, err := core.NewBasicInformation(cfg)
			if err != nil {
				t.Fatalf("NewBasicInformation: %v", err)
			}
			v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x000A)
			if !ok {
				t.Fatal("SoftwareVersionString: ok=false")
			}
			bs, isBounded := v.(tlv.BoundedString)
			if !isBounded {
				t.Fatalf("SoftwareVersionString = %T, want tlv.BoundedString", v)
			}
			if bs.Value == "" {
				t.Error("SoftwareVersionString is empty — constraint min=1 violated")
			}
			if bs.Value != tc.wantStr {
				t.Errorf("SoftwareVersionString = %q, want %q (matter.js BasicInformationServer.ts:71 toString derivation)", bs.Value, tc.wantStr)
			}
			n, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0009)
			if !ok {
				t.Fatal("SoftwareVersion: ok=false")
			}
			if got := n.(uint32); got != tc.wanteNum {
				t.Errorf("SoftwareVersion = %d, want %d", got, tc.wanteNum)
			}
		})
	}
}

// TestParityMatterJS_BasicInfoServer_StartUpShutDownLeaveEvents pins the
// event IDs exported by BasicInformation against the matter.js element
// definition.
//
// Mirrors matter.js packages/model/src/standard/elements/
// basic-information.element.ts:
//   - StartUp (id 0x0000, priority Critical)
//   - ShutDown (id 0x0001, priority Critical)
//   - Leave (id 0x0002, priority Info)
//   - ReachableChanged (id 0x0003, priority Info, conformance "Reachable")
func TestParityMatterJS_BasicInfoServer_StartUpShutDownLeaveEvents(t *testing.T) {
	t.Parallel()
	b := newValidBasicInfo(t)
	events := b.MatterDescribe().Events
	want := map[uint32]string{
		0x0000: "StartUp",
		0x0001: "ShutDown",
		0x0002: "Leave",
		0x0003: "ReachableChanged",
	}
	got := make(map[uint32]bool, len(events))
	for _, ev := range events {
		got[uint32(ev)] = true
	}
	for id, name := range want {
		if !got[id] {
			t.Errorf("description Events missing %s (0x%04X)", name, id)
		}
	}
	if len(events) != 4 {
		t.Errorf("description Events len=%d, want 4 (StartUp/ShutDown/Leave/ReachableChanged)", len(events))
	}
}

// TestParityMatterJS_BasicInfoServer_LocalConfigDisabledAbsent asserts
// that the root BasicInformation cluster does not serve
// LocalConfigDisabled (0x0010).
//
// The attribute LocalConfigDisabled (basic-information.element.ts:78-81)
// is optional. matter.js's initialize (BasicInformationServer.ts:41-119)
// sets no value for it, and the root of its bridge sample states none
// (basicInformation, examples/device-bridge-onoff/src/BridgedDevicesNode.ts:55-64).
func TestParityMatterJS_BasicInfoServer_LocalConfigDisabledAbsent(t *testing.T) {
	t.Parallel()
	b := newValidBasicInfo(t)
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0010)
	if ok {
		t.Errorf("LocalConfigDisabled (0x0010) present on Root = %v — should be absent (matter.js bridge sample omits it)", v)
	}
}

// TestParityMatterJS_BasicInfoServer_ConfigurationVersionDefaultsToOne asserts
// that ConfigurationVersion (0x0018) is served and listed, 1 when the host
// sets none, and that IncreaseConfigurationVersion raises it by one and
// bumps the DataVersion. The attribute is mandatory from cluster revision 6
// (basic-information.element.ts:104, "Rev >= v6") and matter.js defaults it
// to 1 (BasicInformationServer.ts:75). TC-BINFO-3.2 reads it.
func TestParityMatterJS_BasicInfoServer_ConfigurationVersionDefaultsToOne(t *testing.T) {
	t.Parallel()
	cfg := validBasicInfoConfig()
	cfg.ConfigurationVersion = 0
	b, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	if v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0018); !ok || v != uint32(1) {
		t.Fatalf("ConfigurationVersion = %v (%v), want 1", v, ok)
	}
	if !slices.Contains(b.MatterDescribe().Attributes, 0x0018) {
		t.Error("ConfigurationVersion missing from the attribute list")
	}
	dv := b.MatterDataVersion()
	if got := b.IncreaseConfigurationVersion(context.Background()); got != 2 {
		t.Errorf("IncreaseConfigurationVersion = %d, want 2", got)
	}
	if v, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0018); v != uint32(2) {
		t.Errorf("ConfigurationVersion after increase = %v, want 2", v)
	}
	if b.MatterDataVersion() == dv {
		t.Error("IncreaseConfigurationVersion did not bump the DataVersion")
	}

	cfg.ConfigurationVersion = 7 // a host-persisted value is kept
	restored, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := restored.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0018); v != uint32(7) {
		t.Errorf("restored ConfigurationVersion = %v, want 7", v)
	}
	// The version never decreases — matter.js
	// packages/node/test/behaviors/basic-information/ConfigurationVersionTest.ts
	// ("rejects a decrease of configurationVersion").
	restored.RestoreConfigurationVersion(3)
	if v, _ := restored.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0018); v != uint32(7) {
		t.Errorf("ConfigurationVersion after restoring a lower value = %v, want 7", v)
	}
}

// TestParityMatterJS_BasicInfoServer_AsyncObserverMechanism_Unsupported records
// that matter.js's $Changed observers (BasicInformationServer.ts:97-115
// reacts to reachable$Changed) have no counterpart to port. This server
// reports a change through its attribute-change callback, tested by
// TestBasicInfo_HostSetNodeLabel and TestBasicInfo_MatterWriteReportsOrigin
// (basic_information_write_node_label_test.go).
func TestParityMatterJS_BasicInfoServer_AsyncObserverMechanism_Unsupported(t *testing.T) {
	t.Skip("matter.js $Changed observers have no counterpart to port; attribute-change reports are tested in basic_information_write_node_label_test.go")
}

// TestParityMatterJS_BasicInfoServer_SerialNumberOnlyWhenStated: the root
// serves SerialNumber only when the host stated it — matter.js's
// BasicInformationServer defaults no serialNumber
// (BasicInformationServer.ts:54-75, :89-91 at effbe2151), and an unset
// optional attribute is not listed (ValidatedElements.ts:252, :270-278).
// No value is derived from UniqueID.
func TestParityMatterJS_BasicInfoServer_SerialNumberOnlyWhenStated(t *testing.T) {
	t.Parallel()
	cfg := validBasicInfoConfig()
	cfg.SerialNumber = ""
	b, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	if v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x000F); ok {
		t.Errorf("SerialNumber = %v served although the host stated none", v)
	}
	if slices.Contains(b.MatterDescribe().Attributes, datatype.AttributeID(0x000F)) {
		t.Error("SerialNumber listed although the host stated none")
	}
	cfg.SerialNumber = "SN-ROOT"
	b, err = core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	if v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x000F); !ok || v != "SN-ROOT" {
		t.Errorf("stated SerialNumber = %v, %v", v, ok)
	}
	if !slices.Contains(b.MatterDescribe().Attributes, datatype.AttributeID(0x000F)) {
		t.Error("stated SerialNumber not listed")
	}
}

// TestParityMatterJS_BasicInfoServer_UniqueIDStabilityAcrossReconstruction
// pins the UniqueID stability contract: two BasicInformation instances
// built from the same Config must return the same UniqueID.
//
// UniqueID is fixed (quality "F", conformance "Rev >= v4, O",
// basic-information.element.ts:83-86). The means differ: matter.js creates
// a random id when none is set (createUniqueId, BasicInformationServer.ts:161-169)
// and persists it (enableUniqueIdPersistence, BasicInformationServer.ts:157-159); this module derives it from the
// configuration (BD-Matter-UniqueID-Stable).
func TestParityMatterJS_BasicInfoServer_UniqueIDStabilityAcrossReconstruction(t *testing.T) {
	t.Parallel()
	cfg := validBasicInfoConfig()

	b1, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation (first): %v", err)
	}
	b2, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatalf("NewBasicInformation (second): %v", err)
	}

	v1, ok1 := b1.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0012) // UniqueID
	v2, ok2 := b2.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0012)
	if !ok1 || !ok2 {
		t.Fatalf("UniqueID read ok=(%v, %v), both must be true", ok1, ok2)
	}
	s1, s2 := v1.(string), v2.(string)
	if s1 == "" {
		t.Error("first UniqueID is empty")
	}
	if s1 != s2 {
		t.Errorf("UniqueID changed across reconstruction: %q vs %q — must be deterministic from Config", s1, s2)
	}
}

// TestParityMatterJS_BasicInfoServer_InitializeDefaults: a host that sets
// neither HardwareVersionString, ProductLabel nor NodeLabel is served the
// defaults matter.js's initialize sets — the decimal rendering of
// HardwareVersion and the ProductName for both labels, ProductLabel listed
// in AttributeList.
//
// Mirrors matter.js packages/node/src/behaviors/basic-information/
// BasicInformationServer.ts:67 setDefault("productLabel",
// state.productName), :68 setDefault("nodeLabel", state.productName) and
// :70 setDefault("hardwareVersionString", state.hardwareVersion.toString())
// at effbe2151.
func TestParityMatterJS_BasicInfoServer_InitializeDefaults(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		hw   uint16
		want string
	}{{0, "0"}, {7, "7"}, {1234, "1234"}} {
		cfg := validBasicInfoConfig()
		cfg.HardwareVersion, cfg.HardwareVersionStr = tc.hw, ""
		b, err := core.NewBasicInformation(cfg)
		if err != nil {
			t.Fatalf("NewBasicInformation: %v", err)
		}
		v, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0008)
		if s, _ := v.(tlv.BoundedString); s.Value != tc.want {
			t.Errorf("HardwareVersion %d: HardwareVersionString %#v, want %q", tc.hw, v, tc.want)
		}
	}

	b, err := core.NewBasicInformation(validBasicInfoConfig())
	if err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	if v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x000E); !ok || v != validBasicInfoConfig().ProductName {
		t.Errorf("ProductLabel (%v, %v), want the ProductName %q", v, ok, validBasicInfoConfig().ProductName)
	}
	if !slices.Contains(b.MatterDescribe().Attributes, 0x000E) {
		t.Error("AttributeList lacks ProductLabel (0x000E)")
	}
	// A host's own label stays its own.
	cfg := validBasicInfoConfig()
	cfg.ProductLabel = "Label"
	if b, err = core.NewBasicInformation(cfg); err != nil {
		t.Fatalf("NewBasicInformation: %v", err)
	}
	if v, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x000E); v != "Label" {
		t.Errorf("ProductLabel %v, want the host's %q", v, "Label")
	}

	// NodeLabel: empty is the ProductName, and the node starts; a host's
	// own label stays its own.
	cfg = validBasicInfoConfig()
	cfg.NodeLabel = ""
	if b, err = core.NewBasicInformation(cfg); err != nil {
		t.Fatalf("NewBasicInformation with no NodeLabel: %v", err)
	}
	if v, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005); v != (tlv.BoundedString{Value: cfg.ProductName, MaxBytes: 32}) {
		t.Errorf("NodeLabel %#v, want the ProductName %q", v, cfg.ProductName)
	}
	if v, _ := newValidBasicInfo(t).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005); v != (tlv.BoundedString{Value: validBasicInfoConfig().NodeLabel, MaxBytes: 32}) {
		t.Errorf("NodeLabel %#v, want the host's %q", v, validBasicInfoConfig().NodeLabel)
	}
}
