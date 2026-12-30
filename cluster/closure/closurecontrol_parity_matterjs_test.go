// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package closure_test

import (
	"context"
	"encoding/json"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/datatype"
	matterparity "thingfabric.dev/go-fabric/parity"
)

// The subset of the matter.js schema snapshot these tests read. The
// snapshot is the matter.js HEAD pin at parity/schema.json, so asserting
// against it is asserting
// against matter.js rather than against a second hand-typed copy of the
// same numbers — which would agree with the code and with nothing else.
type (
	matterFieldEntry struct {
		ID          uint32 `json:"id"`
		Name        string `json:"name"`
		Conformance string `json:"conformance"`
	}
	matterFeatureEntry struct {
		Name        string `json:"name"`
		Conformance string `json:"conformance"`
	}
	matterClusterEntry struct {
		ID         uint32               `json:"id"`
		Name       string               `json:"name"`
		Revision   uint16               `json:"revision"`
		Attributes []matterFieldEntry   `json:"attributes"`
		Commands   []matterFieldEntry   `json:"commands"`
		Events     []matterFieldEntry   `json:"events"`
		Features   []matterFeatureEntry `json:"features"`
	}
	matterSchemaEnvelope struct {
		Clusters []matterClusterEntry `json:"clusters"`
	}
)

func closureSchema(t *testing.T) matterClusterEntry {
	t.Helper()
	var s matterSchemaEnvelope
	if err := json.Unmarshal(matterparity.SchemaJSON(), &s); err != nil {
		t.Fatalf("unmarshal parity/schema.json: %v", err)
	}
	for i := range s.Clusters {
		if datatype.ClusterID(s.Clusters[i].ID) == closuredef.ClusterID {
			return s.Clusters[i]
		}
	}
	t.Fatalf("matter.js schema has no cluster 0x%04X (ClosureControl)", closuredef.ClusterID)
	return matterClusterEntry{}
}

// idOf resolves a named element's ID from the schema, failing when
// matter.js no longer carries that name. A rename is a drift the port has
// to follow, not a case to skip over.
func idOf(t *testing.T, kind string, entries []matterFieldEntry, name string) uint32 {
	t.Helper()
	for _, e := range entries {
		if e.Name == name {
			return e.ID
		}
	}
	t.Fatalf("matter.js ClosureControl has no %s named %q", kind, name)
	return 0
}

// TestParityMatterJS_ClosureControlClusterRevision pins the cluster
// revision against matter.js HEAD.
func TestParityMatterJS_ClosureControlClusterRevision(t *testing.T) {
	t.Parallel()
	js := closureSchema(t)
	if closuredef.Definition(versiontest.Profile()).Revision != js.Revision {
		t.Errorf("ClusterRevision = %d, want %d (matter.js HEAD for %s 0x%04X)",
			closuredef.Definition(versiontest.Profile()).Revision, js.Revision, js.Name, js.ID)
	}
}

// TestParityMatterJS_ClosureControlAttributeIDs pins every attribute-ID
// constant against matter.js HEAD by name.
func TestParityMatterJS_ClosureControlAttributeIDs(t *testing.T) {
	t.Parallel()
	js := closureSchema(t)
	cases := []struct {
		name string
		got  uint32
	}{
		{"CountdownTime", uint32(closuredef.AttrCountdownTime)},
		{"MainState", uint32(closuredef.AttrMainState)},
		{"CurrentErrorList", uint32(closuredef.AttrCurrentErrorList)},
		{"OverallCurrentState", uint32(closuredef.AttrOverallCurrentState)},
		{"OverallTargetState", uint32(closuredef.AttrOverallTargetState)},
		{"LatchControlModes", uint32(closuredef.AttrLatchControlModes)},
	}
	for _, tc := range cases {
		if want := idOf(t, "attribute", js.Attributes, tc.name); tc.got != want {
			t.Errorf("%s = 0x%04X, want 0x%04X (matter.js HEAD)", tc.name, tc.got, want)
		}
	}
}

// TestParityMatterJS_ClosureControlCommandIDs pins every command-ID
// constant against matter.js HEAD by name.
func TestParityMatterJS_ClosureControlCommandIDs(t *testing.T) {
	t.Parallel()
	js := closureSchema(t)
	cases := []struct {
		name string
		got  uint32
	}{
		{"Stop", uint32(closuredef.CmdStop)},
		{"MoveTo", uint32(closuredef.CmdMoveTo)},
		{"Calibrate", uint32(closuredef.CmdCalibrate)},
	}
	for _, tc := range cases {
		if want := idOf(t, "command", js.Commands, tc.name); tc.got != want {
			t.Errorf("%s = 0x%02X, want 0x%02X (matter.js HEAD)", tc.name, tc.got, want)
		}
	}
}

// TestParityMatterJS_ClosureControlEventIDs pins every event-ID constant
// against matter.js HEAD by name.
func TestParityMatterJS_ClosureControlEventIDs(t *testing.T) {
	t.Parallel()
	js := closureSchema(t)
	cases := []struct {
		name string
		got  uint32
	}{
		{"OperationalError", uint32(closuredef.EventOperationalError)},
		{"MovementCompleted", uint32(closuredef.EventMovementCompleted)},
		{"EngageStateChanged", uint32(closuredef.EventEngageStateChanged)},
		{"SecureStateChanged", uint32(closuredef.EventSecureStateChanged)},
	}
	for _, tc := range cases {
		if want := idOf(t, "event", js.Events, tc.name); tc.got != want {
			t.Errorf("%s = 0x%02X, want 0x%02X (matter.js HEAD)", tc.name, tc.got, want)
		}
	}
}

// TestParityMatterJS_ClosureControlFeatureBits pins each feature bit
// against its position in matter.js's feature list.
//
// A feature's bit is the constraint of its FeatureMap field. ClosureControl
// declares its nine features with the constraints "0" to "8" in order
// (FeatureMap, closure-control.element.ts:23-34), so the index is the bit
// for this cluster. A feature inserted upstream shifts the index of every
// later one and fails here.
func TestParityMatterJS_ClosureControlFeatureBits(t *testing.T) {
	t.Parallel()
	js := closureSchema(t)
	cases := []struct {
		name string
		got  closuredef.Feature
	}{
		{"PS", closuredef.FeaturePositioning},
		{"LT", closuredef.FeatureMotionLatching},
		{"IS", closuredef.FeatureInstantaneous},
		{"SP", closuredef.FeatureSpeed},
		{"VT", closuredef.FeatureVentilation},
		{"PD", closuredef.FeaturePedestrian},
		{"CL", closuredef.FeatureCalibration},
		{"PT", closuredef.FeatureProtection},
		{"MO", closuredef.FeatureManuallyOperable},
	}
	for _, tc := range cases {
		bit := -1
		for i, f := range js.Features {
			if f.Name == tc.name {
				bit = i
				break
			}
		}
		if bit < 0 {
			t.Errorf("matter.js ClosureControl has no feature %q", tc.name)
			continue
		}
		if want := closuredef.Feature(1) << uint(bit); tc.got != want {
			t.Errorf("feature %s = 0x%X, want 0x%X (bit %d in matter.js HEAD declaration order)",
				tc.name, tc.got, want, bit)
		}
	}
}

// TestParityMatterJS_ClosureControlVentilationRequiresPositioning pins the
// conformance rule behind the advertised feature map.
//
// Ventilation is "[PS]" in matter.js, so a server advertising VT without
// PS describes a device the spec does not allow. closure.NewControl refuses
// such a FeatureMap with ErrFeatures; this test holds the exported feature
// set.
func TestParityMatterJS_ClosureControlVentilationRequiresPositioning(t *testing.T) {
	t.Parallel()
	js := closureSchema(t)

	var ventConformance string
	for _, f := range js.Features {
		if f.Name == "VT" {
			ventConformance = f.Conformance
		}
	}
	if ventConformance != "[PS]" {
		t.Fatalf("matter.js VT conformance = %q, want \"[PS]\" — the feature map below assumes it", ventConformance)
	}

	fm := closure.PositioningVentilationFeatures
	if fm&closuredef.FeatureVentilation == 0 {
		t.Error("PositioningVentilationFeatures does not advertise Ventilation")
	}
	if fm&closuredef.FeaturePositioning == 0 {
		t.Error("PositioningVentilationFeatures advertises Ventilation without Positioning, " +
			"which its \"[PS]\" conformance forbids")
	}
}

// TestParityMatterJS_ClosureControlServesEveryMandatoryAttribute pins that
// the server lists and answers every attribute matter.js marks mandatory
// ("M"). A read of one it does not resolve would answer
// UNSUPPORTED_ATTRIBUTE.
func TestParityMatterJS_ClosureControlServesEveryMandatoryAttribute(t *testing.T) {
	t.Parallel()
	js := closureSchema(t)
	srv := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))

	served := make(map[uint32]bool)
	for _, id := range srv.MatterDescribe().Attributes {
		served[uint32(id)] = true
	}

	for _, attr := range js.Attributes {
		if attr.Conformance != "M" {
			continue
		}
		if !served[attr.ID] {
			t.Errorf("attribute %s (0x%04X) is mandatory in matter.js HEAD but the server does not serve it",
				attr.Name, attr.ID)
			continue
		}
		if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attr.ID)); !ok {
			t.Errorf("attribute %s (0x%04X) is listed in description Attributes but MatterRead declines it",
				attr.Name, attr.ID)
		}
	}
}

// TestParityMatterJS_ControlServerListsOnlyServableAttributes is the
// reverse direction: an attribute the server advertises must actually
// resolve. The pair matters: the other half alone passes with a further
// listed attribute nobody answers, this one with a list that lacks a
// mandatory attribute.
func TestParityMatterJS_ControlServerListsOnlyServableAttributes(t *testing.T) {
	t.Parallel()
	srv := mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Profile()}))
	for _, id := range srv.MatterDescribe().Attributes {
		if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok {
			t.Errorf("description Attributes lists 0x%04X but MatterRead declines it", id)
		}
	}
	for _, id := range srv.MatterDescribe().Reportable {
		if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok {
			t.Errorf("description Reportable lists 0x%04X but MatterRead declines it", id)
		}
	}
}
