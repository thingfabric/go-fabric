// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"slices"
	"testing"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// The edges of the bridged endpoint's materialisation that no other test
// reaches.

func bridgedInfoOf(t *testing.T, ep *Endpoint) *mattercore.BridgedDeviceBasicInformation {
	t.Helper()
	for _, s := range ClusterServers(ep) {
		if b, ok := s.(*mattercore.BridgedDeviceBasicInformation); ok {
			return b
		}
	}
	t.Fatal("no BridgedDeviceBasicInformation server")
	return nil
}

func descriptorOf(t *testing.T, ep *Endpoint) *mattercore.Descriptor {
	t.Helper()
	for _, s := range ClusterServers(ep) {
		if d, ok := s.(*mattercore.Descriptor); ok {
			return d
		}
	}
	t.Fatal("no Descriptor server")
	return nil
}

// TestBridgedBasicInformationServesOnlyWhatTheHostStates: without a
// statement of the host the bridged endpoint serves no VendorName,
// VendorID, ProductName, ProductID or ProductLabel — no node-wide
// fallback, no CSA test pair, nothing derived from a host address — as
// matter.js's bridged server backfills uniqueId alone; what the host
// states is served as stated.
func TestBridgedBasicInformationServesOnlyWhatTheHostStates(t *testing.T) {
	t.Parallel()
	ids := []datatype.AttributeID{0x0001, 0x0002, 0x0003, 0x0004, 0x000E} // VendorName, VendorID, ProductName, ProductID, ProductLabel
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	bare := bridgedInfoOf(t, &Endpoint{Version: versiontest.Profile(), ID: 3, DeviceType: 0x0100, SourceKey: StringKey("dev"), Source: deviceTypeSource{dt: 0x0100}})
	for _, id := range ids {
		if v, ok := bare.MatterRead(ctx, id); ok {
			t.Errorf("unstated attribute 0x%04X served as %v", id, v)
		}
		if slices.Contains(bare.MatterDescribe().Attributes, id) {
			t.Errorf("unstated attribute 0x%04X listed", id)
		}
	}
	vendor, product, name, label := datatype.VendorID(0x1234), uint16(0x5678), "Lamp", "Lamp L1"
	stated := bridgedInfoOf(t, &Endpoint{
		Version: versiontest.Profile(),
		ID:      3, DeviceType: 0x0100, SourceKey: StringKey("dev"), Source: deviceTypeSource{dt: 0x0100}, VendorName: "ACME",
		BridgedBasicInformation: bdbidef.Patch{VendorId: &vendor, ProductId: &product, ProductName: &name, ProductLabel: &label},
	})
	for id, want := range map[datatype.AttributeID]any{0x0001: "ACME", 0x0002: vendor, 0x0003: name, 0x0004: product, 0x000E: label} {
		if v, _ := stated.MatterRead(ctx, id); v != want {
			t.Errorf("stated attribute 0x%04X = %v, want %v", id, v, want)
		}
	}
}

// TestDescriptorTagListOnlyWithTags: an endpoint without tags leaves the
// Descriptor's TagList feature off; one with tags turns it on.
func TestDescriptorTagListOnlyWithTags(t *testing.T) {
	t.Parallel()
	const tagListBit = uint32(1)
	untagged := &Endpoint{Version: versiontest.Profile(), ID: 3, DeviceType: 0x0100, SourceKey: StringKey("dev"), Source: deviceTypeSource{dt: 0x0100}}
	if v, _ := descriptorOf(t, untagged).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC); v.(uint32)&tagListBit != 0 {
		t.Errorf("FeatureMap of an untagged endpoint = %v, want TagList off", v)
	}
	tagged := &Endpoint{Version: versiontest.Profile(), ID: 3, DeviceType: 0x0100, SourceKey: StringKey("dev"), Source: deviceTypeSource{dt: 0x0100}, Tags: []descdef.Semtag{{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: 7, Tag: 1}}}
	if v, _ := descriptorOf(t, tagged).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC); v.(uint32)&tagListBit == 0 {
		t.Errorf("FeatureMap of a tagged endpoint = %v, want TagList on", v)
	}
}

// TestServerListNamesEachClusterOnce: a source that supplies a cluster the
// stack mounts as well (here Identify) is listed once in the ServerList.
func TestServerListNamesEachClusterOnce(t *testing.T) {
	t.Parallel()
	ep := &Endpoint{Version: versiontest.Profile(), ID: 3, DeviceType: 0x0100, SourceKey: StringKey("dev"), Source: deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{
		fakeServer{id: 0x0003}, fakeServer{id: 0x0006},
	}}}
	v, _ := descriptorOf(t, ep).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001) // ServerList
	ids, _ := v.([]datatype.ClusterID)
	seen := map[datatype.ClusterID]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("ServerList %v names 0x%04X twice", ids, id)
		}
		seen[id] = true
	}
	if !seen[0x0003] || !seen[0x0006] {
		t.Fatalf("ServerList %v, want Identify and OnOff", ids)
	}
}

// TestRenderSourceKeyEmptyShapes: a key that renders nothing — a nil key,
// or a [SourceKey] whose String is "" — renders as "", the empty identity.
func TestRenderSourceKeyEmptyShapes(t *testing.T) {
	t.Parallel()
	if got := renderSourceKey(StringKey("")); got != "" {
		t.Errorf("renderSourceKey(StringKey(\"\")) = %q, want \"\"", got)
	}
	if got := renderSourceKey(nil); got != "" {
		t.Errorf("renderSourceKey(nil) = %q, want \"\"", got)
	}
}

// TestCommandOnANonSceneClusterKeepsTheScene: only an OnOff, LevelControl
// or ColorControl command ends the endpoint's current scene; a command on
// another cluster leaves it valid.
func TestCommandOnANonSceneClusterKeepsTheScene(t *testing.T) {
	t.Parallel()
	var invoked []uint16
	mgr, _ := groups.NewManager(oneFabricGroupStore{}, nil)
	ep := &Endpoint{
		Version: versiontest.Profile(),
		ID:      7, DeviceType: 0x0100, FriendlyName: "Lamp", SourceKey: StringKey("lamp"),
		Source: deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{
			commandServer{fakeServer: fakeServer{id: 0x0102}, accepted: []datatype.CommandID{0}, invoked: &invoked, ep: 7},
		}},
		groups: mgr,
	}
	var scenes *mattercore.ScenesManagement
	for _, s := range ClusterServers(ep) {
		if sm, ok := s.(*mattercore.ScenesManagement); ok {
			scenes = sm
		}
	}
	if scenes == nil {
		t.Fatal("no stack ScenesManagement server")
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	if _, err := scenes.MatterInvoke(ctx, 0x04, scenesdef.StoreSceneRequest{GroupId: 0, SceneId: 1}); err != nil {
		t.Fatal(err)
	}
	valid := func() bool {
		v, _ := scenes.MatterRead(ctx, 0x0002)
		si, _ := v.([]scenesdef.SceneInfoStruct)
		return len(si) == 1 && si[0].SceneValid
	}
	if !valid() {
		t.Fatal("the stored scene is not current")
	}
	d := NewTopologyDispatcher(makeTopology(ep))
	path := im.ConcreteCommandPath{Endpoint: 7, Cluster: 0x0102, Command: 0x00}
	if res := []im.InvokeResult{d.Invoke(ctx, contract.SubjectOf(ctx), path, nil)}; len(res) != 1 || res[0].Status != contract.StatusSuccess {
		t.Fatalf("results %+v", res)
	}
	if !valid() {
		t.Error("a WindowCovering command ended the current scene")
	}
}

// groupMappedStore is oneFabricGroupStore with group 0x0005 of fabric 1
// mapped to key set 1.
type groupMappedStore struct{ oneFabricGroupStore }

func (groupMappedStore) ListGroupKeyMappings(_ context.Context, fabric datatype.FabricIndex) ([]store.GroupKeyMapping, error) {
	if fabric != 1 {
		return nil, nil
	}
	return []store.GroupKeyMapping{{FabricIndex: 1, GroupID: 0x0005, GroupKeySetID: 1}}, nil
}

// TestScenesOfAGroupNeedTheGroupKeyMapping: the stack's ScenesManagement
// knows a group by the fabric's GroupKeyMap — a scene of a mapped group is
// added, one of an unmapped group refused.
func TestScenesOfAGroupNeedTheGroupKeyMapping(t *testing.T) {
	t.Parallel()
	mgr, err := groups.NewManager(groupMappedStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ep := &Endpoint{
		Version: versiontest.Profile(),
		ID:      7, DeviceType: 0x0100, FriendlyName: "Lamp", SourceKey: StringKey("lamp"),
		Source: deviceTypeSource{dt: 0x0100},
		groups: mgr,
	}
	var scenes *mattercore.ScenesManagement
	for _, s := range ClusterServers(ep) {
		if sm, ok := s.(*mattercore.ScenesManagement); ok {
			scenes = sm
		}
	}
	if scenes == nil {
		t.Fatal("no stack ScenesManagement server")
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	for _, tc := range []struct {
		group datatype.GroupID
		want  contract.Status
	}{{0x0005, contract.StatusSuccess}, {0x0006, contract.StatusInvalidCommand}} {
		r, err := scenes.MatterInvoke(ctx, 0x00, scenesdef.AddSceneRequest{GroupId: tc.group, SceneId: 1})
		if err != nil {
			t.Fatalf("AddScene for group %#x: %v", tc.group, err)
		}
		if got := r.(scenesdef.AddSceneResponse).Status; got != tc.want {
			t.Errorf("AddScene for group %#x: status %v, want %v", tc.group, got, tc.want)
		}
	}
}
