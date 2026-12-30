// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestUnchangedWriteKeepsTheDataVersionParity: on a bridged endpoint, whose
// cluster versions the endpoint keeps, a write that leaves the cluster as
// it was advances no DataVersion and is recorded as unchanged for the
// report; a write that changes a value advances it. matter.js
// advances a datasource's version only for a commit that changed a value
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// 2fc8945be, advanceVersion) and holds an equal value — a list deep-equal
// to the one held included — as no change (isDeepEqual, Datasource.ts:1695).
// A list ADD always changes the list. A host server that names the written
// attribute on every write, as one that cannot tell a change does
// (contract.ClusterServer.MatterWrite), advances the version with every
// successful write.
func TestUnchangedWriteKeepsTheDataVersionParity(t *testing.T) {
	t.Parallel()
	light, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Bridged: true})
	if err != nil {
		t.Fatal(err)
	}
	labels, err := mattercore.NewUserLabel(mattercore.UserLabelConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	bridged, err := mattercore.NewBridgedDeviceBasicInformation(mattercore.BridgedConfig{Version: versiontest.Profile(), UniqueID: "u-1", NodeLabel: "lamp"})
	if err != nil {
		t.Fatal(err)
	}
	host := onTimeServer()
	host.id = 0xFFF1FC01 // a manufacturer cluster beside OnOff
	d := gateDispatcher(t, datatype.PrivilegeAdminister, light, labels, bridged, host)

	label := func(l string) spec.List[userlabeldef.LabelStruct] {
		return spec.List[userlabeldef.LabelStruct]{{Label: l, Value: "v"}}
	}
	add := func(p im.ConcreteAttributePath) im.ConcreteAttributePath {
		p.HasListIndex, p.ListAppend = true, true
		return p
	}
	onTime := concreteAttrPath(2, onoffdef.ClusterID, onoffdef.AttrOnTime)
	labelList := concreteAttrPath(2, userlabeldef.ClusterID, userlabeldef.AttrLabelList)
	nodeLabel := concreteAttrPath(2, bdbidef.ClusterID, bdbidef.AttrNodeLabel)
	hostOnTime := concreteAttrPath(2, datatype.ClusterID(host.id), datatype.AttributeID(gateOnTime))
	one := func(p im.ConcreteAttributePath, v any) []im.AttributeWrite { return []im.AttributeWrite{writeOf(p, v)} }
	steps := []struct {
		name    string
		writes  []im.AttributeWrite
		changed bool
	}{
		{"OnTime 7 (generated, wrapped)", one(onTime, uint16(7)), true},
		{"OnTime 7 again", one(onTime, uint16(7)), false},
		{"OnTime 8", one(onTime, uint16(8)), true},
		{"LabelList [a] (generated list)", one(labelList, label("a")), true},
		{"LabelList [a] again", one(labelList, label("a")), false},
		// A chunked list write: the REPLACE of the list held changes
		// nothing, the ADD always changes the list.
		{"LabelList [a] again, then ADD b", []im.AttributeWrite{writeOf(labelList, label("a")), writeOf(add(labelList), label("b"))}, true},
		{"NodeLabel lamp (hand-written), as it was", one(nodeLabel, "lamp"), false},
		{"NodeLabel desk", one(nodeLabel, "desk"), true},
		{"host server without the capability, value as it was", one(hostOnTime, uint16(0)), true},
	}
	for _, s := range steps {
		path := s.writes[0].Path
		before, ok := d.CurrentDataVersion(context.Background(), 2, path.Cluster)
		if !ok {
			t.Fatalf("%s: no DataVersion", s.name)
		}
		out := im.HandleWrite(caseCtx(false), d, contract.SubjectOf(caseCtx(false)), im.WriteRequest{Writes: s.writes})
		resp := out.Response
		if len(resp.Responses) != len(s.writes) {
			t.Fatalf("%s: %+v", s.name, resp.Responses)
		}
		for _, r := range resp.Responses {
			if r.Status.Status != contract.StatusSuccess {
				t.Fatalf("%s: %+v", s.name, resp.Responses)
			}
		}
		after, _ := d.CurrentDataVersion(context.Background(), 2, path.Cluster)
		if moved := after != before; moved != s.changed {
			t.Errorf("%s: DataVersion %d → %d, want advanced %v", s.name, before, after, s.changed)
		}
		// The verdict in the results (im.WriteResult.Commit): every
		// successful write carries one, naming the attribute only when it
		// changed.
		named := false
		for _, r := range out.Results {
			if r.Commit == nil {
				t.Fatalf("%s: a successful write without a Commit: %+v", s.name, r)
			}
			for _, id := range r.Commit.Changed {
				named = named || id == path.Attribute
			}
		}
		if named != s.changed {
			t.Errorf("%s: Commit names the written attribute %v, want %v", s.name, named, s.changed)
		}
	}
}
