// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"maps"
	"testing"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// testSurface are the policies a test device gets: the version alone.
var testSurface = surface.Policies{Version: surface.Matter16}

// testSurfaceOf is testSurface, at the first version that has the type of the
// name when testSurface's does not.
func testSurfaceOf(name string) surface.Policies {
	for _, p := range append([]*schema.VersionProfile{versiontest.Profile()}, schema.VersionProfiles()...) {
		if typesAt(p).byName[name] != nil {
			return surface.Policies{Version: surface.Version(p.Line())}
		}
	}
	return testSurface
}

// testOptions are the Options a test device of a given name gets.
func testOptions(name string) Options {
	return Options{Surface: testSurfaceOf(name), StableKey: endpoint.StringKey("test:" + name), Name: name, Tags: fixtureTags[name]}
}

// nopGroupStore is a group store with one fabric and nothing else, so the
// assembler mounts Groups and ScenesManagement where the type mandates
// them.
type nopGroupStore struct{}

func (nopGroupStore) GetFabric(context.Context, datatype.FabricIndex) (store.FabricRecord, error) {
	return store.FabricRecord{FabricIndex: 1}, nil
}

func (nopGroupStore) ListFabrics(context.Context) ([]store.FabricRecord, error) { return nil, nil }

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

// assemble runs devices through the endpoint assembler, as a host's
// snapshot does, with the node's group state configured.
func assemble(t *testing.T, devices ...*Device) *endpoint.Topology {
	t.Helper()
	mgr, err := groups.NewManager(nopGroupStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := endpointtest.AssemblerConfig()
	cfg.Groups = mgr
	a, err := endpoint.New(memstore.New(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	specs := make([]endpoint.Spec, 0, len(devices))
	for _, d := range devices {
		specs = append(specs, d.Spec())
	}
	topo, err := a.Assemble(context.Background(), []endpoint.Snapshot{{Scope: "test", Endpoints: specs}})
	if err != nil {
		t.Fatal(err)
	}
	return topo
}

// violationsOf returns the device-type violations of the bridged endpoints
// (the device and its parts), leaving the unpublished root and aggregator
// out.
func violationsOf(topo *endpoint.Topology) []endpoint.DeviceTypeViolation {
	var out []endpoint.DeviceTypeViolation
	all := endpoint.ValidateDeviceTypes(topo)
	for i := range all {
		if ep := topo.FindByID(all[i].Endpoint); ep != nil && (ep.IsRoot() || ep.IsAggregator()) {
			continue
		}
		out = append(out, all[i])
	}
	return out
}

// The kit's per-cluster statements by cluster id, for the tests that walk
// every device type or every cluster without naming its generated package:
// the untyped form a <cluster>def.Declare compiles to, merged the same way.
// There is no public form of these: a host declares the cluster.

// withFeatures states the FeatureMap selection of a cluster.
func withFeatures(clusterID datatype.ClusterID, features uint32) Declaration {
	return clusterOption{decl: specserver.ClusterDeclaration{Cluster: clusterID, Features: features, HasFeatures: true}, mount: true}
}

// withInitial states initial attribute values of a cluster.
func withInitial(clusterID datatype.ClusterID, values map[datatype.AttributeID]any) Declaration {
	initial := maps.Clone(values)
	if initial == nil {
		initial = map[datatype.AttributeID]any{}
	}
	return clusterOption{decl: specserver.ClusterDeclaration{Cluster: clusterID, Initial: initial}}
}

// withElements states optional elements of a cluster.
func withElements(clusterID datatype.ClusterID, opts specserver.Selection) Declaration {
	return clusterOption{decl: specserver.ClusterDeclaration{Cluster: clusterID, Elements: opts}, mount: true}
}

// withOptional mounts an optional cluster with its default server.
func withOptional(clusterID datatype.ClusterID) Declaration {
	return clusterOption{decl: specserver.ClusterDeclaration{Cluster: clusterID}, mount: true}
}

// withServer states the host's own server of a cluster.
func withServer(srv contract.ClusterServer) Declaration {
	return clusterOption{decl: specserver.ClusterDeclaration{Cluster: srv.MatterDescribe().ID, Server: srv}}
}
