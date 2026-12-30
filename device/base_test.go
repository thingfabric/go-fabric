// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"slices"
	"strings"
	"testing"

	boolstatedef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	powersourcedef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	pscdef "thingfabric.dev/go-fabric/cluster/spec/powersourceconfiguration"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestBaseOptionalServers: the Base device type's plain optional server
// clusters are FixedLabel and UserLabel — matter.js
// packages/model/src/standard/elements/base.element.ts:46-47 at 2fc8945be —
// read from the snapshot; Binding (:45, `Simple & Client`) is not among
// them.
func TestBaseOptionalServers(t *testing.T) {
	t.Parallel()
	ids := make([]datatype.ClusterID, 0, len(baseOptionalServers(versiontest.Profile())))
	for _, r := range baseOptionalServers(versiontest.Profile()) {
		ids = append(ids, r.ID)
		if r.Conformance != "O" || r.Definition == nil {
			t.Errorf("%s: conformance %q, definition %v", r.Name, r.Conformance, r.Definition != nil)
		}
	}
	if !slices.Equal(ids, []datatype.ClusterID{fixedlabeldef.ClusterID, userlabeldef.ClusterID}) {
		t.Errorf("Base optional servers %#04x, want FixedLabel and UserLabel", ids)
	}
}

// TestBaseOptionalOnEveryType: every device type that constructs with its
// defaults accepts FixedLabel and UserLabel by declaration and mounts the
// module's servers after its own clusters; the declared labels are served.
func TestBaseOptionalOnEveryType(t *testing.T) {
	t.Parallel()
	fixed := []fixedlabeldef.LabelStruct{{Label: "room", Value: "hall"}}
	user := []userlabeldef.LabelStruct{{Label: "owner", Value: "me"}}
	for _, ty := range Types(versiontest.Profile()) {
		if _, refused := refusedDefaults[ty.Name]; refused {
			continue
		}
		t.Run(ty.Name, func(t *testing.T) {
			t.Parallel()
			d, err := New(context.Background(), ty, testOptions(ty.Name), append([]Declaration{
				fixedlabeldef.Declare{Initial: fixedlabeldef.Patch{LabelList: &fixed}},
				userlabeldef.Declare{Initial: userlabeldef.Patch{LabelList: &user}},
			}, initialFor(ty.Name)...)...)
			if err != nil {
				t.Fatal(err)
			}
			if d.Type().ID != ty.ID {
				t.Error("the device's type is not the type it was built from")
			}
			if _, listed := ty.Server(fixedlabeldef.ClusterID); listed {
				return // a type that lists the cluster itself
			}
			ids := serverIDs(d.Servers())
			if n := len(ids); n < 2 || ids[n-2] != fixedlabeldef.ClusterID || ids[n-1] != userlabeldef.ClusterID {
				t.Fatalf("servers %#04x: FixedLabel and UserLabel are not mounted after the type's", ids)
			}
			if got := wrapseam.Wrap[fixedlabeldef.Server](d.Server(fixedlabeldef.ClusterID)).Get(context.Background()).LabelList; !slices.Equal(got, fixed) {
				t.Errorf("FixedLabel %+v", got)
			}
			if got := wrapseam.Wrap[userlabeldef.Server](d.Server(userlabeldef.ClusterID)).Get(context.Background()).LabelList; !slices.Equal(got, user) {
				t.Errorf("UserLabel %+v", got)
			}
		})
	}
}

// TestBaseOptionalConformsAndRefuses: an OnOffLight with both labels has
// no device-type violation; an over-long label is refused at
// construction; a cluster neither the type nor Base allows stays refused.
func TestBaseOptionalConformsAndRefuses(t *testing.T) {
	t.Parallel()
	fixed := []fixedlabeldef.LabelStruct{{Label: "room", Value: "hall"}}
	d, err := NewOnOffLight(context.Background(), testOptions("l"),
		fixedlabeldef.Declare{Initial: fixedlabeldef.Patch{LabelList: &fixed}}, userlabeldef.Declare{})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range violationsOf(assemble(t, d.Device)) {
		t.Errorf("device type violation: %s", v)
	}
	long := []fixedlabeldef.LabelStruct{{Label: strings.Repeat("x", 40), Value: "v"}}
	if _, err := NewOnOffLight(context.Background(), testOptions("l"), fixedlabeldef.Declare{Initial: fixedlabeldef.Patch{LabelList: &long}}); err == nil {
		t.Error("an over-long label was accepted")
	}
	_, err = NewOnOffLight(context.Background(), testOptions("l"), boolstatedef.Declare{})
	if err == nil || !strings.Contains(err.Error(), "no server cluster requirement for cluster 0x0045") {
		t.Errorf("BooleanState on an OnOffLight: %v, want the refusal", err)
	}
}

// TestBridgedPowerSourceServers: the BridgedNode device type's servers
// under the condition BridgedPowerSourceInfo are PowerSourceConfiguration
// (`BridgedPowerSourceInfo, D`) and PowerSource (`BridgedPowerSourceInfo`) —
// matter.js packages/model/src/standard/elements/bridged-node.element.ts:22-23
// at 2fc8945be — read from the generated type with their definitions, and
// the condition is the Base device type's (base.element.ts:40).
func TestBridgedPowerSourceServers(t *testing.T) {
	t.Parallel()
	got := typesAt(versiontest.Profile()).bridgedPowerSource
	if len(got) != 2 || got[0].ID != pscdef.ClusterID || got[1].ID != powersourcedef.ClusterID ||
		got[0].Mandatory || got[1].Mandatory || got[0].Definition == nil || got[1].Definition == nil {
		t.Fatalf("bridged power-source servers %+v, want PowerSourceConfiguration and PowerSource with their definitions", got)
	}
	for _, b := range versiontest.Profile().BaseDeviceTypes() {
		if slices.Contains(b.Conditions, ConditionBridgedPowerSourceInfo) {
			return
		}
	}
	t.Errorf("no Base device type declares the condition %s", ConditionBridgedPowerSourceInfo)
}
