// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"testing"

	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	onoffsrv "thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// nopGroupStore is a group store with one fabric and nothing else.
type nopGroupStore struct{}

func (nopGroupStore) GetFabric(context.Context, datatype.FabricIndex) (store.FabricRecord, error) {
	return store.FabricRecord{FabricIndex: 1}, nil
}

func (nopGroupStore) ListFabrics(context.Context) ([]store.FabricRecord, error) {
	return nil, nil
}

func (nopGroupStore) ListGroupKeySets(context.Context, datatype.FabricIndex) ([]store.GroupKeySet, error) {
	return nil, nil
}

func (nopGroupStore) ListGroupKeyMappings(context.Context, datatype.FabricIndex) ([]store.GroupKeyMapping, error) {
	return nil, nil
}

func (nopGroupStore) ListGroupTable(context.Context, datatype.FabricIndex) ([]store.GroupTableEntry, error) {
	return nil, nil
}

func (nopGroupStore) UpsertGroupTableEntry(context.Context, store.GroupTableEntry) error { return nil }

func (nopGroupStore) RemoveGroupTableEntry(context.Context, datatype.FabricIndex, datatype.GroupID) error {
	return nil
}

func (nopGroupStore) ListGroupcastGroups(context.Context, datatype.FabricIndex) ([]store.GroupcastGroup, error) {
	return nil, nil
}

func (nopGroupStore) UpsertGroupcastGroup(context.Context, store.GroupcastGroup) error { return nil }

func (nopGroupStore) RemoveGroupcastGroup(context.Context, datatype.FabricIndex, datatype.GroupID) error {
	return nil
}

func (nopGroupStore) RemoveGroup(context.Context, datatype.FabricIndex, datatype.GroupID) error {
	return nil
}

// deviceTypeSource is a source of a given device type with given servers.
type deviceTypeSource struct {
	dt      datatype.DeviceTypeID
	servers []contract.ClusterServer
}

func (d deviceTypeSource) MatterDeviceType() datatype.DeviceTypeID {
	return d.dt
}
func (d deviceTypeSource) MatterClusterServers() []contract.ClusterServer { return d.servers }

func clusterIDs(servers []contract.ClusterServer) []datatype.ClusterID {
	ids := make([]datatype.ClusterID, 0, len(servers))
	for _, s := range servers {
		ids = append(ids, s.MatterDescribe().ID)
	}
	return ids
}

func countCluster(servers []contract.ClusterServer, id uint32) (n int, stack bool) {
	for _, s := range servers {
		if s.MatterDescribe().ID == datatype.ClusterID(id) {
			n++
			_, stack = s.(*mattercore.Groups)
		}
	}
	return n, stack
}

// TestGroupsServerIsMountedWhereTheDeviceTypeMandatesIt pins the mounting
// rule: with the node's group state configured, an OnOffLight / plug
// endpoint serves the stack's Groups server whether or not its source
// supplied one (a supplied one is replaced), a device type that does not
// mandate Groups gets it only when its source asked for it, and without
// group state the source's set is served unchanged.
func TestGroupsServerIsMountedWhereTheDeviceTypeMandatesIt(t *testing.T) {
	t.Parallel()
	mgr, err := groups.NewManager(nopGroupStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	onoff := fakeServer{id: 0x0006}
	stub := fakeServer{id: uint32(groupsdef.ClusterID)}

	cases := []struct {
		name      string
		dt        datatype.DeviceTypeID
		servers   []contract.ClusterServer
		groups    *groups.Manager
		wantCount int
		wantStack bool
	}{
		{"OnOffLight without a supplied Groups", 0x0100, []contract.ClusterServer{onoff}, mgr, 1, true},
		{"OnOffPlugInUnit with the stub replaced", 0x010A, []contract.ClusterServer{onoff, stub}, mgr, 1, true},
		{"WindowCovering (Groups conditional) without one", 0x0202, []contract.ClusterServer{fakeServer{id: 0x0102}}, mgr, 0, false},
		{"WindowCovering that asked for Groups", 0x0202, []contract.ClusterServer{fakeServer{id: 0x0102}, stub}, mgr, 1, true},
		{"no group state keeps the source's set", 0x0100, []contract.ClusterServer{onoff, stub}, nil, 1, false},
		{"no group state, nothing supplied", 0x0100, []contract.ClusterServer{onoff}, nil, 0, false},
	}
	for _, tc := range cases {
		ep := &Endpoint{
			Version: versiontest.Profile(),
			ID:      7, DeviceType: tc.dt, FriendlyName: "Lamp", SourceKey: StringKey("lamp"),
			Source: deviceTypeSource{dt: tc.dt, servers: tc.servers}, groups: tc.groups,
		}
		servers := ClusterServers(ep)
		n, stack := countCluster(servers, uint32(groupsdef.ClusterID))
		if n != tc.wantCount || (n > 0 && stack != tc.wantStack) {
			t.Errorf("%s: Groups servers = %d (stack=%v), want %d (stack=%v); clusters %v", tc.name, n, stack, tc.wantCount, tc.wantStack, clusterIDs(servers))
		}
		if tc.wantStack {
			if ids := clusterIDs(servers); len(ids) < 2 || ids[0] != 0x0003 || ids[1] != groupsdef.ClusterID {
				t.Errorf("%s: cluster order %v, want Identify then Groups first", tc.name, ids)
			}
			// The ServerList the Descriptor serves names it once.
			for _, srv := range servers {
				d, ok := srv.(*mattercore.Descriptor)
				if !ok {
					continue
				}
				v, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
				list, _ := v.([]datatype.ClusterID)
				seen := 0
				for _, id := range list {
					if id == groupsdef.ClusterID {
						seen++
					}
				}
				if seen != 1 {
					t.Errorf("%s: ServerList %v names Groups %d times", tc.name, list, seen)
				}
			}
		}
	}
}

// TestAssemblerStampsGroupState pins that the assembler hands its group
// state to every bridged endpoint it builds.
func TestAssemblerStampsGroupState(t *testing.T) {
	t.Parallel()
	mgr, _ := groups.NewManager(nopGroupStore{}, nil)
	a, err := New(&oneEndpointStore{}, Config{Version: versiontest.Profile(), VendorID: 1, ProductID: 1, Groups: mgr}, nil)
	if err != nil {
		t.Fatal(err)
	}
	topo, err := a.Assemble(context.Background(), []Snapshot{{Scope: "s", Endpoints: []Spec{{
		StableKey: StringKey("k"), DeviceType: 0x0100, FriendlyName: "Lamp",
		Source: deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{fakeServer{id: 0x0006}}},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	bridged := topo.Bridged()
	if len(bridged) != 1 || bridged[0].groups != mgr {
		t.Fatalf("bridged endpoints %+v do not carry the group state", bridged)
	}
	if n, stack := countCluster(ClusterServers(bridged[0]), uint32(groupsdef.ClusterID)); n != 1 || !stack {
		t.Fatal("assembled OnOffLight endpoint does not serve the stack's Groups server")
	}
}

// oneEndpointStore is a minimal identity store for the assembler test.
type oneEndpointStore struct{ rec *Record }

func (s *oneEndpointStore) GetEndpoint(context.Context, SourceKey) (Record, error) {
	if s.rec == nil {
		return Record{}, ErrNotFound
	}
	return *s.rec, nil
}

func (s *oneEndpointStore) UpsertEndpointAssigning(_ context.Context, rec Record) (datatype.EndpointNumber, error) {
	if rec.EndpointID == 0 {
		rec.EndpointID = 2
	}
	s.rec = &rec
	return rec.EndpointID, nil
}

func (s *oneEndpointStore) ListEndpoints(context.Context, string) ([]Record, error) {
	if s.rec == nil {
		return nil, nil
	}
	return []Record{*s.rec}, nil
}

func (s *oneEndpointStore) RemoveEndpoint(context.Context, SourceKey) error { return nil }

func (s *oneEndpointStore) EraseEndpoints(context.Context) error { s.rec = nil; return nil }

// TestScenesServerReplacesTheStub pins the stack's ScenesManagement server
// on a light endpoint with group state: it replaces a source's stub, serves
// matter.js's SceneTableSize (128) and SceneNames feature, and is tied to the
// Groups server (matter.js GroupsServer → ScenesManagementServer
// removeScenesForGroupOnFabric).
func TestScenesServerReplacesTheStub(t *testing.T) {
	t.Parallel()
	mgr, _ := groups.NewManager(nopGroupStore{}, nil)
	ep := &Endpoint{
		Version: versiontest.Profile(),
		ID:      7, DeviceType: 0x0100, FriendlyName: "Lamp", SourceKey: StringKey("lamp"),
		Source: deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{fakeServer{id: 0x0006}, fakeServer{id: uint32(scenesdef.ClusterID)}}}, // a source's own ScenesManagement stub
		groups: mgr,
	}
	servers := ClusterServers(ep)
	if n, stack := countCluster(servers, uint32(groupsdef.ClusterID)); n != 1 || !stack {
		t.Fatal("no stack Groups server")
	}
	var scenes contract.ClusterServer
	n := 0
	for _, s := range servers {
		if s.MatterDescribe().ID == 0x0062 {
			scenes = s
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d ScenesManagement servers, want 1", n)
	}
	if _, ok := scenes.(*mattercore.ScenesManagement); !ok {
		t.Fatalf("ScenesManagement is %T, want the stack's server", scenes)
	}
	if v, _ := scenes.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001); v != uint16(128) {
		t.Fatalf("SceneTableSize = %v, want 128", v)
	}
	if v, _ := scenes.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC); v != uint32(1) {
		t.Fatalf("FeatureMap = %v, want 1 (SceneNames)", v)
	}
}

// TestStackClustersMountWhereTheEndpointOptsIn: an endpoint opts into an
// optional Groups or ScenesManagement (Spec.OptIn) and the assembler mounts
// the stack's server, as matter.js's MutableEndpoint.with adds a behavior
// (`with(this: MutableEndpoint`, MutableEndpoint.ts:95-113). That only a
// device type which allows the cluster gets it is this module's rule.
func TestStackClustersMountWhereTheEndpointOptsIn(t *testing.T) {
	t.Parallel()
	mgr, err := groups.NewManager(nopGroupStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const scenes = scenesdef.ClusterID
	cases := []struct {
		name       string
		dt         uint16
		optIn      []datatype.ClusterID
		wantGroups int
		wantScenes int
	}{
		{"WindowCovering without opting in", 0x0202, nil, 0, 0},
		{"WindowCovering opting into Groups", 0x0202, []datatype.ClusterID{groupsdef.ClusterID}, 1, 0},
		{"Pump opting into both", 0x0303, []datatype.ClusterID{groupsdef.ClusterID, scenes}, 1, 1},
		{"TemperatureSensor, which allows neither", 0x0302, []datatype.ClusterID{groupsdef.ClusterID, scenes}, 0, 0},
		{"an id the assembler does not mount", 0x0202, []datatype.ClusterID{0x0008}, 0, 0},
	}
	for _, tc := range cases {
		spec := Spec{OptIn: tc.optIn}
		ep := &Endpoint{
			Version: versiontest.Profile(),
			ID:      7, DeviceType: datatype.DeviceTypeID(tc.dt), FriendlyName: "Thing", SourceKey: StringKey("thing"),
			Source: deviceTypeSource{dt: datatype.DeviceTypeID(tc.dt), servers: []contract.ClusterServer{fakeServer{id: 0xFFF1_FC00}}},
			OptIn:  spec.OptIn, groups: mgr,
		}
		servers := ClusterServers(ep)
		if n, _ := countCluster(servers, uint32(groupsdef.ClusterID)); n != tc.wantGroups {
			t.Errorf("%s: Groups servers %d, want %d (%v)", tc.name, n, tc.wantGroups, clusterIDs(servers))
		}
		if n, _ := countCluster(servers, uint32(scenes)); n != tc.wantScenes {
			t.Errorf("%s: ScenesManagement servers %d, want %d (%v)", tc.name, n, tc.wantScenes, clusterIDs(servers))
		}
	}
}

// TestScenesMountWiresOnOffScenesPort pins the OnOff server's scenes port:
// mounting ScenesManagement hands it the endpoint's server (matter.js
// OnOffServer reaches ScenesManagementServer through its agent,
// OnOffServer.ts:117, :161-164, :180-183), and the endpoint then leaves the
// invalidation after OnOff commands to that server, which invalidates only
// on a change of OnOff (:98-101, :120-123); another OnOff server keeps the
// endpoint's invalidation after every command.
func TestScenesMountWiresOnOffScenesPort(t *testing.T) {
	t.Parallel()
	mgr, _ := groups.NewManager(oneFabricGroupStore{}, nil)
	light, err := onoffsrv.New(onoffsrv.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	ep := &Endpoint{
		Version: versiontest.Profile(),
		ID:      7, DeviceType: 0x0100, FriendlyName: "Lamp", SourceKey: StringKey("lamp"),
		Source: deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{light}},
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
	if !light.MatterInvalidatesScenes() {
		t.Fatal("the OnOff server has no scenes port after the mount")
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
	ep.invalidateSceneOnCommand(light, 0x0006)
	if !valid() {
		t.Fatal("the endpoint invalidated after a command of an OnOff server that does so itself")
	}
	ep.invalidateSceneOnCommand(fakeServer{id: 0x0006}, 0x0006)
	if valid() {
		t.Fatal("the endpoint left the scene valid after another OnOff server's command")
	}
}

// oneFabricGroupStore is nopGroupStore with fabric 1 stored.
type oneFabricGroupStore struct{ nopGroupStore }

func (oneFabricGroupStore) ListFabrics(context.Context) ([]store.FabricRecord, error) {
	return []store.FabricRecord{{FabricIndex: 1}}, nil
}

// TestWildcardInvokeInvalidatesTheSceneAsAConcreteOne: a
// wildcard-endpoint command — every group command's shape — ends the
// validity of the endpoint's current scene as the same command on a
// concrete path does, for a server that does not invalidate itself.
// matter.js runs a wildcard or group invoke per endpoint through the same
// command as a concrete one (CommandInvokeResponse.ts:336-367), and the
// invalidation sits in the command (`override on()`, OnOffServer.ts:98-101,
// and `override off()`, OnOffServer.ts:120-123).
func TestWildcardInvokeInvalidatesTheSceneAsAConcreteOne(t *testing.T) {
	t.Parallel()
	for _, wildcard := range []bool{false, true} {
		var invoked []uint16
		mgr, _ := groups.NewManager(oneFabricGroupStore{}, nil)
		ep := &Endpoint{
			Version: versiontest.Profile(),
			ID:      7, DeviceType: 0x0100, FriendlyName: "Lamp", SourceKey: StringKey("lamp"),
			Source: deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{commandServer{fakeServer: fakeServer{id: 0x0006}, accepted: []datatype.CommandID{0}, invoked: &invoked, ep: 7}}},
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
		var res []im.InvokeResult
		if wildcard {
			res = d.InvokeAuthorized(ctx, contract.SubjectOf(ctx), im.WildcardCommandPath{Cluster: 0x0006, Command: 0x00}, nil, nil)
		} else {
			res = []im.InvokeResult{d.Invoke(ctx, contract.SubjectOf(ctx), im.ConcreteCommandPath{Endpoint: 7, Cluster: 0x0006, Command: 0x00}, nil)}
		}
		if len(res) != 1 || res[0].Status != contract.StatusSuccess {
			t.Fatalf("wildcard=%v: results %+v", wildcard, res)
		}
		if valid() {
			t.Errorf("wildcard=%v: the scene stayed valid after an OnOff command", wildcard)
		}
	}
}
