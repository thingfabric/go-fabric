// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// Device types and clusters of the test topologies.
const (
	dtRootNode   = 0x0016
	dtAggregator = 0x000E
	dtBridged    = 0x0013
	dtPlug       = 0x010A
	dtOnOffLight = 0x0100
	clBasicInfo  = 0x0028
	clBridgedBI  = 0x0039
)

// report builds an interaction.Report.
type report struct{ r interaction.Report }

func (b *report) attr(ep datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID, v spec.Node, version uint32) *report {
	b.r.Attributes = append(b.r.Attributes, interaction.AttributeData{
		Path:        im.ConcreteAttributePath{Endpoint: ep, Cluster: cluster, Attribute: attr, HasEndpoint: true, HasCluster: true, HasAttribute: true},
		DataVersion: new(datatype.DataVersion(version)), Value: v,
	})
	return b
}

// cluster adds a cluster's global attributes and the given values; its
// AttributeList names them all.
func (b *report) cluster(ep datatype.EndpointNumber, cluster datatype.ClusterID, featureMap uint64, values map[datatype.AttributeID]spec.Node, accepted ...uint64) *report {
	ids := make([]uint64, 0, 5+len(values))
	ids = append(ids, uint64(spec.AttrClusterRevision), uint64(spec.AttrFeatureMap), uint64(spec.AttrAttributeList), uint64(spec.AttrAcceptedCommandList), uint64(spec.AttrGeneratedCommandList))
	keys := make([]uint32, 0, len(values))
	for id := range values {
		keys = append(keys, uint32(id))
	}
	slices.Sort(keys)
	for _, id := range keys {
		b.attr(ep, cluster, datatype.AttributeID(id), values[datatype.AttributeID(id)], 1)
		ids = append(ids, uint64(id))
	}
	b.attr(ep, cluster, spec.AttrClusterRevision, uintNode(1), 1)
	b.attr(ep, cluster, spec.AttrFeatureMap, uintNode(featureMap), 1)
	b.attr(ep, cluster, spec.AttrAttributeList, listNode(ids...), 1)
	b.attr(ep, cluster, spec.AttrAcceptedCommandList, listNode(accepted...), 1)
	b.attr(ep, cluster, spec.AttrGeneratedCommandList, listNode(), 1)
	return b
}

func structNode(fields ...uint64) spec.Node {
	n := spec.Node{El: tlv.Element{Type: tlv.TypeStructure, IsContainer: true}}
	for i, f := range fields {
		c := uintNode(f)
		c.El.Tag = tlv.ContextTag(uint8(i)) //nolint:gosec // a test field index
		n.Children = append(n.Children, c)
	}
	return n
}

func deviceTypes(dts ...uint64) spec.Node {
	n := spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}}
	for _, dt := range dts {
		n.Children = append(n.Children, structNode(dt, 1))
	}
	return n
}

func ids16(vs ...uint16) []uint64 {
	out := make([]uint64, 0, len(vs))
	for _, v := range vs {
		out = append(out, uint64(v))
	}
	return out
}

// endpoint adds an endpoint's Descriptor, and each server cluster with an
// attribute 0 when it is not the Descriptor; dts nil leaves the
// DeviceTypeList out.
func (b *report) endpoint(ep datatype.EndpointNumber, dts []uint64, servers []uint32, parts ...uint16) *report {
	sl := make([]uint64, 0, len(servers))
	for _, c := range servers {
		sl = append(sl, uint64(c))
	}
	values := map[datatype.AttributeID]spec.Node{
		descriptor.AttrServerList: listNode(sl...),
		descriptor.AttrClientList: listNode(),
		descriptor.AttrPartsList:  listNode(ids16(parts...)...),
	}
	if dts != nil {
		values[descriptor.AttrDeviceTypeList] = deviceTypes(dts...)
	}
	b.cluster(ep, descriptor.ClusterID, 0, values)
	for _, c := range servers {
		if datatype.ClusterID(c) != descriptor.ClusterID {
			b.cluster(ep, datatype.ClusterID(c), 0, map[datatype.AttributeID]spec.Node{0: boolNode(false)})
		}
	}
	return b
}

// bridge is a bridge of n plugs: the root, an aggregator on endpoint 1
// (full-family), plugs 2..n+1 below it.
func bridge(n int) *report {
	b := &report{}
	plugs := make([]uint16, 0, n)
	for i := range n {
		plugs = append(plugs, uint16(2+i)) //nolint:gosec // a small test count
	}
	b.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID), clBasicInfo}, append([]uint16{1}, plugs...)...)
	b.endpoint(1, []uint64{dtAggregator}, []uint32{uint32(descriptor.ClusterID)}, plugs...)
	for _, p := range plugs {
		b.endpoint(datatype.EndpointNumber(p), []uint64{dtBridged, dtPlug}, []uint32{uint32(descriptor.ClusterID), clBridgedBI, uint32(onoff.ClusterID)})
	}
	return b
}

// recorder collects the hooks a node calls.
type recorder struct {
	mu  sync.Mutex
	log []string
}

func (r *recorder) add(s string) {
	r.mu.Lock()
	r.log = append(r.log, s)
	r.mu.Unlock()
}

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.log
	r.log = nil
	return out
}

// observe registers the recorder on n (Config.observe).
func (r *recorder) observe(n *Node) {
	n.OnEndpointInstalled(func(_ context.Context, ep *Endpoint) { r.add(fmt.Sprintf("endpoint %d", ep.Number())) })
	n.OnClusterInstalled(func(_ context.Context, ep *Endpoint, c *Cluster) {
		r.add(fmt.Sprintf("cluster %d/%s", ep.Number(), c.Name()))
	})
	n.OnClusterReplaced(func(_ context.Context, ep *Endpoint, c *Cluster) {
		r.add(fmt.Sprintf("replaced %d/%s", ep.Number(), c.Name()))
	})
	n.OnClusterDeleted(func(_ context.Context, ep *Endpoint, c *Cluster) {
		r.add(fmt.Sprintf("deleted %d/%s", ep.Number(), c.Name()))
	})
	n.OnChanged(func(_ context.Context) { r.add("changed") })
}

// logRecorder is a slog handler keeping the messages.
type logRecorder struct {
	mu   sync.Mutex
	msgs []string
}

func (h *logRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *logRecorder) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *logRecorder) WithGroup(string) slog.Handler            { return h }
func (h *logRecorder) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.msgs = append(h.msgs, r.Message)
	h.mu.Unlock()
	return nil
}

func (h *logRecorder) has(msg string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.msgs, msg)
}

// testNode is a node over st with a recorder and no network; the hooks of
// its loading are dropped.
func testNode(t *testing.T, st Store) (*Node, *recorder, *logRecorder) {
	t.Helper()
	n, rec, logs := loadedNode(t, st)
	rec.take()
	return n, rec, logs
}

// loadedNode is testNode with the hooks of the loading kept.
func loadedNode(t *testing.T, st Store) (*Node, *recorder, *logRecorder) {
	t.Helper()
	rec, logs := &recorder{}, &logRecorder{}
	n, err := NewNode(context.Background(), NodeConfig{ID: "n", Store: st, Interaction: interaction.Bind(nil, interaction.Config{}), observe: rec.observe, Logger: slog.New(logs)})
	if err != nil {
		t.Fatal(err)
	}
	return n, rec, logs
}

var wildcard = newScope([]im.ConcreteAttributePath{{}}, false)

// tree describes the installed tree: "ep:type:owner" per endpoint.
func tree(n *Node) string {
	eps := n.Endpoints()
	parts := make([]string, 0, len(eps))
	for _, ep := range eps {
		owner := "-"
		if o := ep.Owner(); o != nil {
			owner = strconv.Itoa(int(o.Number()))
		}
		parts = append(parts, fmt.Sprintf("%d:%#x:%s", ep.Number(), ep.DeviceType(), owner))
	}
	return strings.Join(parts, " ")
}

// TestStructureBridge: a bridge's report installs the tree with its owners
// (#synchronizeDescriptor, ClientStructure.ts:1005-1120; #placeParts,
// ClientStructure.ts:1412-1460): the aggregator's full-family list makes it
// the plugs' parent; the root keeps its RootNode type with an unknown
// revision (:1034-1050); the root's clusters are announced, an endpoint's
// come with it (#install, ClientStructure.ts:1332-1368).
func TestStructureBridge(t *testing.T) {
	t.Parallel()
	n, rec, _ := testNode(t, &MemoryStore{})
	n.apply(wildcard, &bridge(2).r, true)
	if got := tree(n); got != "0:0x16:- 1:0xe:0 2:0x10a:1 3:0x10a:1" {
		t.Fatalf("tree %s", got)
	}
	root := n.Endpoint(0)
	if _, ok := root.DeviceRevision(); ok || root.Name() != "RootNode" || root.Classification() != schema.DeviceClassNode || !root.Installed() {
		t.Fatal("root")
	}
	plug := n.Endpoint(2)
	if rev, ok := plug.DeviceRevision(); !ok || rev != 1 || plug.Name() != "OnOffPlugInUnit" || plug.Classification() != schema.DeviceClassSimple {
		t.Fatalf("plug %s %d", plug.Name(), rev)
	}
	if c := plug.Cluster(onoff.ClusterID); c == nil || c.Definition() == nil || !c.Supports(onoff.AttrOnOff) || len(plug.Clusters()) != 3 {
		t.Fatal("plug clusters")
	}
	if plug.Cluster(0x7777) != nil || n.Endpoint(9) != nil || len(n.Endpoint(1).Parts()) != 2 {
		t.Fatal("lookups")
	}
	want := []string{"cluster 0/Descriptor", "cluster 0/BasicInformation", "endpoint 1", "endpoint 2", "endpoint 3", "changed"}
	if got := rec.take(); !slices.Equal(got, want) {
		t.Fatalf("hooks %v, want %v", got, want)
	}
}

// TestStructureTree: a tree-composed endpoint owns the parts it names; of
// several ordinary claimants one wins with a warning; a full-family claim
// yields to an ordinary one (ClientStructure.ts:1412-1460,
// ClientStructure.ts:1591-1631 at 2fc8945be).
func TestStructureTree(t *testing.T) {
	t.Parallel()
	n, _, logs := testNode(t, &MemoryStore{})
	b := &report{}
	b.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID)}, 1, 2, 3, 4)
	b.endpoint(1, []uint64{dtOnOffLight}, []uint32{uint32(descriptor.ClusterID)}, 3)
	b.endpoint(2, []uint64{dtOnOffLight}, []uint32{uint32(descriptor.ClusterID)}, 3)
	b.endpoint(3, []uint64{dtOnOffLight}, []uint32{uint32(descriptor.ClusterID)})
	b.endpoint(4, []uint64{dtAggregator}, []uint32{uint32(descriptor.ClusterID)}, 3)
	n.apply(wildcard, &b.r, true)
	if got := tree(n); got != "0:0x16:- 1:0x100:0 2:0x100:0 3:0x100:1 4:0xe:0" {
		t.Fatalf("tree %s", got)
	}
	if !logs.has("matter.controller.client.several_parents") {
		t.Fatal("no warning for several ordinary claimants")
	}
}

// TestStructureInstallsInTheOrderTheListsArrived: the parts of two owners
// are installed in the order their owners' PartsLists first arrived, not by
// number; a list reported again keeps its place.
func TestStructureInstallsInTheOrderTheListsArrived(t *testing.T) {
	t.Parallel()
	n, rec, _ := testNode(t, &MemoryStore{})
	desc := []uint32{uint32(descriptor.ClusterID)}
	light := []uint64{dtOnOffLight}
	installed := func(b *report) []string {
		n.apply(wildcard, &b.r, true)
		return slices.DeleteFunc(rec.take(), func(s string) bool { return !strings.HasPrefix(s, "endpoint ") })
	}
	b := &report{}
	b.endpoint(0, []uint64{dtRootNode}, desc, 1, 2, 3).endpoint(3, light, desc).endpoint(1, light, desc).endpoint(2, light, desc)
	if got, want := installed(b), []string{"endpoint 1", "endpoint 2", "endpoint 3"}; !slices.Equal(got, want) {
		t.Fatalf("installed %v, want %v", got, want)
	}
	// Parts the root names follow the root's list, the oldest.
	b = &report{}
	b.endpoint(0, []uint64{dtRootNode}, desc, 1, 2, 3, 10, 20, 30)
	b.endpoint(2, light, desc, 20).endpoint(1, light, desc, 10).endpoint(3, light, desc, 30)
	b.endpoint(10, light, desc).endpoint(20, light, desc).endpoint(30, light, desc)
	if got, want := installed(b), []string{"endpoint 10", "endpoint 20", "endpoint 30"}; !slices.Equal(got, want) {
		t.Fatalf("installed %v, want %v", got, want)
	}
	// Parts the root does not name follow their owners' lists, 3, 1, 2.
	b = &report{}
	b.endpoint(2, light, desc, 20, 21).endpoint(1, light, desc, 10, 11).endpoint(3, light, desc, 30, 31)
	b.endpoint(11, light, desc).endpoint(21, light, desc).endpoint(31, light, desc)
	if got, want := installed(b), []string{"endpoint 31", "endpoint 11", "endpoint 21"}; !slices.Equal(got, want) {
		t.Fatalf("installed %v, want %v", got, want)
	}
}

// TestStructureUnknownCompositionWaits: a part whose claimant has not
// reported its device types waits until it does (ClientStructure.ts:1601-1606
// at 2fc8945be).
func TestStructureUnknownCompositionWaits(t *testing.T) {
	t.Parallel()
	n, rec, _ := testNode(t, &MemoryStore{})
	b := &report{}
	b.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID)}, 1, 2)
	b.endpoint(1, nil, []uint32{uint32(descriptor.ClusterID)}, 2)
	b.endpoint(2, []uint64{dtOnOffLight}, []uint32{uint32(descriptor.ClusterID)})
	n.apply(wildcard, &b.r, true)
	if got := tree(n); got != "0:0x16:- 1:0xffffffff:0" {
		t.Fatalf("tree %s", got)
	}
	rec.take()
	n.apply(wildcard, &(&report{}).attr(1, descriptor.ClusterID, descriptor.AttrDeviceTypeList, deviceTypes(dtOnOffLight), 2).r, true)
	if got := tree(n); got != "0:0x16:- 1:0x100:0 2:0x100:1" {
		t.Fatalf("tree after the device types %s", got)
	}
	if got := rec.take(); !slices.Equal(got, []string{"endpoint 2", "changed"}) {
		t.Fatalf("hooks %v", got)
	}
}

// TestStructureRootListErases: an endpoint the root no longer names is erased
// with its store; one that still holds a named endpoint is kept with a
// warning (ClientStructure.ts:1533-1566 at 2fc8945be).
func TestStructureRootListErases(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	n, rec, logs := testNode(t, st)
	n.apply(wildcard, &bridge(2).r, true)
	rec.take()
	b := &report{}
	b.attr(0, descriptor.ClusterID, descriptor.AttrPartsList, listNode(1, 2), 2)
	b.attr(1, descriptor.ClusterID, descriptor.AttrPartsList, listNode(2), 2)
	n.apply(wildcard, &b.r, true)
	if got := tree(n); got != "0:0x16:- 1:0xe:0 2:0x10a:1" {
		t.Fatalf("tree %s", got)
	}
	if got := rec.take(); !slices.Equal(got, []string{"changed"}) {
		t.Fatalf("hooks %v", got)
	}
	eps, _ := st.Load(context.Background(), "n")
	for _, e := range eps {
		if e.Number == 3 {
			t.Fatal("the erased endpoint is still stored")
		}
	}
	// The aggregator is gone from the root's list, its plug is not: both
	// stay.
	n.apply(wildcard, &(&report{}).attr(0, descriptor.ClusterID, descriptor.AttrPartsList, listNode(2), 3).r, true)
	if got := tree(n); got != "0:0x16:- 1:0xe:0 2:0x10a:1" || !logs.has("matter.controller.client.endpoint_kept") {
		t.Fatalf("tree %s", got)
	}
	// Both gone: the aggregator is erased with its plug.
	n.apply(wildcard, &(&report{}).attr(0, descriptor.ClusterID, descriptor.AttrPartsList, listNode(), 4).r, true)
	if got := tree(n); got != "0:0x16:-" {
		t.Fatalf("tree %s", got)
	}
}

// TestStructureServerList: a cluster the ServerList drops is deleted with its
// store (ClientStructure.ts:1065-1097, ClientStructure.ts:1276-1327 at
// 2fc8945be) — unless the peer sends data for it in the same report
// (ClientStructure.ts:678-688).
func TestStructureServerList(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	n, rec, logs := testNode(t, st)
	n.apply(wildcard, &bridge(2).r, true)
	rec.take()
	b := &report{}
	b.attr(2, onoff.ClusterID, onoff.AttrOnOff, boolNode(true), 2)
	b.attr(2, descriptor.ClusterID, descriptor.AttrServerList, listNode(uint64(descriptor.ClusterID), clBridgedBI), 2)
	b.attr(3, descriptor.ClusterID, descriptor.AttrServerList, listNode(uint64(descriptor.ClusterID), clBridgedBI), 2)
	n.apply(wildcard, &b.r, true)
	if got := rec.take(); !slices.Equal(got, []string{"deleted 3/OnOff", "changed"}) {
		t.Fatalf("hooks %v", got)
	}
	if n.Endpoint(3).Cluster(onoff.ClusterID) != nil || n.Endpoint(2).Cluster(onoff.ClusterID) == nil {
		t.Fatal("deletion")
	}
	if _, _, ok := stored(t, st, 3, onoff.ClusterID); ok {
		t.Fatal("the deleted cluster is still stored")
	}
	// Data after the list in the same report cancels the deletion too.
	b = &report{}
	b.attr(2, descriptor.ClusterID, descriptor.AttrServerList, listNode(uint64(descriptor.ClusterID), clBridgedBI), 3)
	b.attr(2, onoff.ClusterID, onoff.AttrOnOff, boolNode(false), 3)
	n.apply(wildcard, &b.r, true)
	if n.Endpoint(2).Cluster(onoff.ClusterID) == nil || !logs.has("matter.controller.client.cluster_kept") {
		t.Fatal("a cluster with data in the report was deleted")
	}
	// A cluster that comes back is installed afresh.
	n.apply(wildcard, &(&report{}).cluster(3, onoff.ClusterID, 0, map[datatype.AttributeID]spec.Node{0: boolNode(true)}).r, true)
	if got := rec.take(); !slices.Equal(got, []string{"changed", "cluster 3/OnOff", "changed"}) {
		t.Fatalf("hooks %v", got)
	}
}

// TestStructureAttributeListAndFeatures: a shrinking AttributeList prunes the
// stored values (ClientStructure.ts:804-817 at 2fc8945be) and, with a changed
// FeatureMap, rebuilds the shape (ClientStructure.ts:768-795).
func TestStructureAttributeListAndFeatures(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	n, rec, _ := testNode(t, st)
	b := bridge(1)
	b.cluster(2, onoff.ClusterID, 0, map[datatype.AttributeID]spec.Node{onoff.AttrOnOff: boolNode(true), onoff.AttrOnTime: uintNode(5)})
	n.apply(wildcard, &b.r, true)
	rec.take()
	c := n.Endpoint(2).Cluster(onoff.ClusterID)
	if _, ok := c.Value(onoff.AttrOnTime); !ok {
		t.Fatal("no OnTime")
	}
	b = &report{}
	b.attr(2, onoff.ClusterID, spec.AttrFeatureMap, uintNode(uint64(onoff.FeatureLighting)), 2)
	b.attr(2, onoff.ClusterID, spec.AttrAttributeList, listNode(0, 0xFFF8, 0xFFF9, 0xFFFB, 0xFFFC, 0xFFFD), 2)
	n.apply(wildcard, &b.r, true)
	if got := rec.take(); !slices.Equal(got, []string{"replaced 2/OnOff", "changed"}) {
		t.Fatalf("hooks %v", got)
	}
	if _, ok := c.Value(onoff.AttrOnTime); ok || !slices.Equal(c.Features(), []string{"LT"}) || c.Supports(onoff.AttrOnTime) {
		t.Fatalf("after the change: features %v", c.Features())
	}
	if values, _, _ := stored(t, st, 2, onoff.ClusterID); len(values) != 6 {
		t.Fatalf("stored %d values", len(values))
	}
	// A report that changes nothing of the definition keeps the shape.
	n.apply(wildcard, &(&report{}).attr(2, onoff.ClusterID, spec.AttrClusterRevision, uintNode(1), 3).r, true)
	if got := rec.take(); !slices.Equal(got, []string{"changed"}) {
		t.Fatalf("hooks %v", got)
	}
}

// TestStructureVersionAndFabricFilter: the version is taken only from a read
// covering the whole cluster (ClientStructure.ts:614-617 at 2fc8945be); an
// interaction with another fabric filter than the subscription's stores
// nothing (ClientStructure.ts:588-591).
func TestStructureVersionAndFabricFilter(t *testing.T) {
	t.Parallel()
	n, _, _ := testNode(t, &MemoryStore{})
	n.apply(wildcard, &bridge(1).r, true)
	c := n.Endpoint(2).Cluster(onoff.ClusterID)
	specific := newScope([]im.ConcreteAttributePath{{Endpoint: 2, Cluster: onoff.ClusterID, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}}, false)
	n.apply(specific, &(&report{}).attr(2, onoff.ClusterID, 0, boolNode(true), 9).r, true)
	if v, _ := c.Version(); v != 1 {
		t.Fatalf("a specific read set version %d", v)
	}
	if v, _ := c.Value(0); !v.El.Bool {
		t.Fatal("value not applied")
	}
	n.apply(newScope([]im.ConcreteAttributePath{{}}, true), &(&report{}).attr(2, onoff.ClusterID, 0, boolNode(false), 10).r, true)
	if v, _ := c.Value(0); !v.El.Bool {
		t.Fatal("an unfiltered read was stored")
	}
	n.apply(wildcard, &(&report{}).attr(2, onoff.ClusterID, 0, boolNode(false), 11).r, true)
	if v, _ := c.Version(); v != 11 {
		t.Fatalf("version %d after a wildcard read", v)
	}
}

// TestStructureVersionAbsent: a report on the whole cluster that states no data
// version leaves the cluster's version unknown, in the image and the store, and
// no filter is sent for it; matter.js caches 0 (ClientStructure.ts:614-616 at
// 2fc8945be). Version 0 is known, and its filter is sent.
func TestStructureVersionAbsent(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	n, _, _ := testNode(t, st)
	n.apply(wildcard, &bridge(1).r, true)
	c := n.Endpoint(2).Cluster(onoff.ClusterID)
	filter := func() *datatype.DataVersion {
		n.mu.Lock()
		defer n.mu.Unlock()
		for _, f := range n.s.injectVersionFilters(wildcard, false) {
			if f.Endpoint == 2 && f.Cluster == onoff.ClusterID {
				return new(f.DataVersion)
			}
		}
		return nil
	}
	r := (&report{}).attr(2, onoff.ClusterID, 0, boolNode(true), 0)
	r.r.Attributes[0].DataVersion = nil
	n.apply(wildcard, &r.r, true)
	if v, ok := c.Version(); ok {
		t.Errorf("version %d after a report that states none", v)
	}
	if f := filter(); f != nil {
		t.Errorf("a filter for version %d after a report that states none", *f)
	}
	if _, v, ok := stored(t, st, 2, onoff.ClusterID); !ok || v != nil {
		t.Errorf("stored version %v (cluster stored: %v), want none", v, ok)
	}
	if v, _ := c.Value(0); !v.El.Bool {
		t.Error("the value was not applied")
	}
	n.apply(wildcard, &(&report{}).attr(2, onoff.ClusterID, 0, boolNode(false), 0).r, true)
	if v, ok := c.Version(); !ok || v != 0 {
		t.Errorf("version %d (known: %v) after a report at version 0", v, ok)
	}
	if f := filter(); f == nil || *f != 0 {
		t.Errorf("filter %v, want one for version 0", f)
	}
}

// TestStructureReload: a node on the same store loads the same tree and emits
// its events once (ClientStructure.ts:223-276 at 2fc8945be); a cached cluster
// whose values its cached AttributeList omits forgets its version
// (ClientStructure.ts:857-880).
func TestStructureReload(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	first, _, _ := testNode(t, st)
	first.apply(wildcard, &bridge(2).r, true)
	want := tree(first)
	_ = st.Save(context.Background(), "n", 3, onoff.ClusterID, map[datatype.AttributeID][]byte{0x7777: mustEncode(t, uintNode(1))}, new(datatype.DataVersion(5)))
	second, rec, _ := loadedNode(t, st)
	if got := tree(second); got != want {
		t.Fatalf("reloaded tree %s, want %s", got, want)
	}
	want2 := []string{"cluster 0/Descriptor", "cluster 0/BasicInformation", "endpoint 1", "endpoint 2", "endpoint 3", "changed"}
	if got := rec.take(); !slices.Equal(got, want2) {
		t.Fatalf("hooks %v", got)
	}
	if _, ok := second.Endpoint(3).Cluster(onoff.ClusterID).Version(); ok {
		t.Fatal("the unlisted seed value kept the version")
	}
	if v, ok := second.Endpoint(2).Cluster(onoff.ClusterID).Version(); !ok || v != 1 {
		t.Fatal("a clean cluster lost its version")
	}
	// Erase forgets the image and the store.
	if err := second.Erase(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := tree(second); got != "0:0x16:-" {
		t.Fatalf("after Erase %s", got)
	}
	// An unreadable stored value is skipped.
	_ = st.Save(context.Background(), "n", 1, descriptor.ClusterID, map[datatype.AttributeID][]byte{0: {0x15}}, nil)
	if _, _, logs := testNode(t, st); !logs.has("matter.controller.client.cache_value_unreadable") {
		t.Fatal("no warning for an unreadable value")
	}
}

func mustEncode(t *testing.T, n spec.Node) []byte {
	t.Helper()
	b, err := encodeValue(n)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// emissionOrder names the emissions of one mutate: "event <endpoint>",
// "changed" or "structure".
func emissionOrder(em []emission) []string {
	var got []string
	for i := range em {
		e := &em[i]
		switch e.kind {
		case emitEvent:
			got = append(got, fmt.Sprint("event ", e.event.Path.Endpoint))
		case emitChanged:
			got = append(got, "changed")
		default:
			got = append(got, "structure")
		}
	}
	return got
}

// mutateEmissions applies r to n's structure and returns its emissions.
func mutateEmissions(n *Node, r *interaction.Report) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.s.mutate(wildcard, r, true, nil)
	return emissionOrder(n.s.takeEmissions())
}

// switchClusterID is the Switch cluster, which no endpoint of bridge has.
const switchClusterID = 0x003B

// TestStructureEvents: an event is delivered before the structure events
// unless matter.js's #emitEvent delays it to after them
// (ClientStructure.ts:626-651, :637-646, :505-512 at 2fc8945be): an
// endpoint with data in the report or an unknown one delays it, and once
// one event of the report is delayed every later one is too, so the
// device's order is kept (:638-639): event 3, of an installed endpoint
// without data, follows the delayed event 2.
func TestStructureEvents(t *testing.T) {
	t.Parallel()
	n, _, _ := testNode(t, &MemoryStore{})
	n.apply(wildcard, &bridge(2).r, true)
	ev := func(ep datatype.EndpointNumber) interaction.EventData {
		return interaction.EventData{Path: im.ConcreteEventPath{Endpoint: ep, Cluster: onoff.ClusterID, HasEndpoint: true, HasCluster: true, HasEvent: true}}
	}
	b := &report{}
	b.attr(2, onoff.ClusterID, 0, boolNode(true), 3)
	b.r.Events = []interaction.EventData{ev(2), ev(3), ev(9)}
	if got := mutateEmissions(n, &b.r); !slices.Equal(got, []string{"changed", "event 2", "event 3", "event 9"}) {
		t.Fatalf("emissions %v", got)
	}

	// An event of an installed endpoint without data and with its cluster is
	// delivered first (ClientStructure.ts:648-650).
	b = &report{}
	b.attr(2, onoff.ClusterID, 0, boolNode(false), 4)
	b.r.Events = []interaction.EventData{ev(3)}
	if got := mutateEmissions(n, &b.r); !slices.Equal(got, []string{"event 3", "changed"}) {
		t.Fatalf("emissions %v", got)
	}
}

// TestParityMatterJS_ClientEventNotificationDelayed ports two cases of
// ClientEventNotificationTest.ts at 2fc8945be (matter.js #5030), on two of the
// conditions under which #emitEvent delays an event: an earlier one in
// delayedEvents (ClientStructure.ts:638-639) and a cluster without a
// behavior (`endpoint.clusters.get`, ClientStructure.ts:642-643);
// "delays an event for a cluster the endpoint does not hold" is this
// module's own case.
func TestParityMatterJS_ClientEventNotificationDelayed(t *testing.T) {
	t.Parallel()
	ev := func(ep datatype.EndpointNumber, cluster datatype.ClusterID, number uint64) interaction.EventData {
		return interaction.EventData{Number: datatype.EventNumber(number), Path: im.ConcreteEventPath{Endpoint: ep, Cluster: cluster, HasEndpoint: true, HasCluster: true, HasEvent: true}}
	}

	// "emits an event that arrives before its cluster's data once the read
	// installed the cluster", ClientEventNotificationTest.ts:1058-1120. There
	// the read installs the cluster; here the endpoint holds it already. Go
	// merges a report's chunks and applies its data before its events
	// (structure.go mutate), so the merged form pins that the event is emitted
	// after the data, with the cluster resolvable.
	t.Run("emits an event with its cluster's data after the cluster is installed", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNode(t, &MemoryStore{})
		n.apply(wildcard, &bridge(1).r, true)
		b := &report{}
		b.attr(2, onoff.ClusterID, 0, boolNode(true), 3)
		b.r.Events = []interaction.EventData{ev(2, onoff.ClusterID, 1)}
		if got := mutateEmissions(n, &b.r); !slices.Equal(got, []string{"changed", "event 2"}) {
			t.Fatalf("emissions %v", got)
		}
		n.mu.Lock()
		c := n.s.endpoints[2].clusters[onoff.ClusterID]
		n.mu.Unlock()
		if c == nil || c.current == nil {
			t.Fatal("the event's cluster has no behaviour when the event is emitted")
		}
	})

	// The event-only variant (ClientStructure.ts:642-643): an event for a
	// cluster the installed endpoint does not hold, in a report without data
	// for that endpoint, is delayed behind the report's change instead of
	// emitted first.
	t.Run("delays an event for a cluster the endpoint does not hold", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNode(t, &MemoryStore{})
		n.apply(wildcard, &bridge(2).r, true)
		b := &report{}
		b.attr(2, onoff.ClusterID, 0, boolNode(true), 3)
		b.r.Events = []interaction.EventData{ev(3, switchClusterID, 1)}
		if got := mutateEmissions(n, &b.r); !slices.Equal(got, []string{"changed", "event 3"}) {
			t.Fatalf("emissions %v", got)
		}
	})

	// ClientEventNotificationTest.ts:1122-1167. Event 10 is of a cluster the
	// endpoint does not hold, event 11 of BasicInformation.
	t.Run("emits the events of a read in the order the device sent them when an earlier one is delayed", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNode(t, &MemoryStore{})
		n.apply(wildcard, &bridge(1).r, true)
		r := &interaction.Report{Version: versiontest.Profile(), Events: []interaction.EventData{ev(0, switchClusterID, 10), ev(0, clBasicInfo, 11)}}
		n.mu.Lock()
		n.s.mutate(wildcard, r, true, nil)
		em := n.s.takeEmissions()
		n.mu.Unlock()
		var got []uint64
		for i := range em {
			if e := &em[i]; e.kind == emitEvent {
				got = append(got, uint64(e.event.Number))
			}
		}
		if !slices.Equal(got, []uint64{10, 11}) {
			t.Fatalf("event order %v, want [10 11]", got)
		}
	})
}

// TestStructureHookPanics: a panicking structure hook is logged, never
// raised (ClientStructureEvents.ts:155-161).
func TestStructureHookPanics(t *testing.T) {
	t.Parallel()
	logs := &logRecorder{}
	boom := func(context.Context, *Endpoint, *Cluster) { panic("boom") }
	n, err := NewNode(context.Background(), NodeConfig{ID: "n", Interaction: interaction.Bind(nil, interaction.Config{}), Logger: slog.New(logs)})
	if err != nil {
		t.Fatal(err)
	}
	n.OnEndpointInstalled(func(context.Context, *Endpoint) { panic("boom") })
	n.OnClusterInstalled(boom)
	n.OnClusterReplaced(boom)
	n.OnClusterDeleted(boom)
	n.apply(wildcard, &bridge(1).r, true)
	n.apply(wildcard, &(&report{}).attr(2, descriptor.ClusterID, descriptor.AttrServerList, listNode(uint64(descriptor.ClusterID)), 2).r, true)
	n.apply(wildcard, &(&report{}).attr(0, descriptor.ClusterID, spec.AttrFeatureMap, uintNode(1), 2).r, true)
	if !logs.has("matter.controller.client.hook_failed") {
		t.Fatal("no log")
	}
}

// TestStructureVersionFilters: one filter per covered cluster with a known
// version; with refreshChangesOmitted none where a changes-omitted attribute
// could hide behind it (ClientStructure.ts:300-338,
// ClientStructure.ts:1970-1988 at 2fc8945be).
func TestStructureVersionFilters(t *testing.T) {
	t.Parallel()
	n, _, _ := testNode(t, &MemoryStore{})
	b := bridge(1)
	b.cluster(2, powerSource, 0, map[datatype.AttributeID]spec.Node{0: uintNode(1), 0x000B: uintNode(3300)})
	b.cluster(1, powerSource, 0, map[datatype.AttributeID]spec.Node{0: uintNode(1)})
	n.apply(wildcard, &b.r, true)
	n.mu.Lock()
	all := n.s.injectVersionFilters(wildcard, false)
	refreshed := n.s.injectVersionFilters(wildcard, true)
	plug := n.s.injectVersionFilters(newScope([]im.ConcreteAttributePath{{Endpoint: 2, HasEndpoint: true}}, false), false)
	n.mu.Unlock()
	has := func(fs []im.DataVersionFilter, ep datatype.EndpointNumber, c uint32) bool {
		return slices.ContainsFunc(fs, func(f im.DataVersionFilter) bool {
			return f.Endpoint == ep && f.Cluster == datatype.ClusterID(c) && f.DataVersion == 1
		})
	}
	if len(all) != 8 || !has(all, 2, powerSource) || !has(all, 1, powerSource) {
		t.Fatalf("filters %+v", all)
	}
	if len(refreshed) != 7 || has(refreshed, 2, powerSource) || !has(refreshed, 1, powerSource) {
		t.Fatalf("refreshed filters %+v", refreshed)
	}
	if len(plug) != 4 {
		t.Fatalf("endpoint 2 filters %+v", plug)
	}
	// Without the peer's AttributeList every changes-omitted attribute of the
	// definition counts (ClientStructure.ts:1970-1988).
	n.apply(wildcard, &(&report{}).attr(1, powerSource, spec.AttrAttributeList, listNode(), 2).r, true)
	n.mu.Lock()
	refreshed = n.s.injectVersionFilters(wildcard, true)
	n.mu.Unlock()
	if has(refreshed, 1, powerSource) {
		t.Fatal("a cluster without its AttributeList kept its filter")
	}
	// AccessControl's AuxiliaryAcl (0x0007) is "C"
	// ("AuxiliaryAcl", access-control.element.ts:66-68).
	n.apply(wildcard, &(&report{}).cluster(0, 0x001F, 0, map[datatype.AttributeID]spec.Node{0: listNode(), 0x0007: listNode()}).r, true)
	n.apply(wildcard, &(&report{}).cluster(1, 0x001F, 0, map[datatype.AttributeID]spec.Node{0: listNode()}).r, true)
	n.mu.Lock()
	refreshed = n.s.injectVersionFilters(wildcard, true)
	n.mu.Unlock()
	if has(refreshed, 0, 0x001F) || !has(refreshed, 1, 0x001F) {
		t.Fatalf("AccessControl's filters %+v", refreshed)
	}
}

const powerSource = 0x002F

// TestStructureRetractedClaim: a part a list stops naming loses that claimant
// and goes to the remaining one (ClientStructure.ts:1412-1428 at 2fc8945be).
func TestStructureRetractedClaim(t *testing.T) {
	t.Parallel()
	n, _, _ := testNode(t, &MemoryStore{})
	b := &report{}
	b.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID)}, 1, 2)
	b.endpoint(1, nil, []uint32{uint32(descriptor.ClusterID)}, 2)
	b.endpoint(2, []uint64{dtOnOffLight}, []uint32{uint32(descriptor.ClusterID)})
	n.apply(wildcard, &b.r, true)
	n.apply(wildcard, &(&report{}).attr(1, descriptor.ClusterID, descriptor.AttrPartsList, listNode(), 2).r, true)
	if got := tree(n); got != "0:0x16:- 1:0xffffffff:0 2:0x100:0" {
		t.Fatalf("tree %s", got)
	}
}

// TestStructurePartsCycleRefused: a PartsList that names the root, the
// claimant itself or one of the claimant's ancestors does not make the
// claimed endpoint a child of its own descendant; the root's later list and
// Erase end normally.
func TestStructurePartsCycleRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		b    func() *report
		want string
	}{
		{"root named by its child", func() *report {
			b := &report{}
			b.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID)}, 1)
			b.endpoint(1, []uint64{dtOnOffLight}, []uint32{uint32(descriptor.ClusterID)}, 0)
			return b
		}, "0:0x16:- 1:0x100:0"},
		{"an endpoint naming itself", func() *report {
			b := &report{}
			b.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID)}, 1)
			b.endpoint(1, []uint64{dtOnOffLight}, []uint32{uint32(descriptor.ClusterID)}, 1)
			return b
		}, "0:0x16:- 1:0x100:0"},
		{"two endpoints naming each other", func() *report {
			b := &report{}
			b.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID)}, 1, 2)
			b.endpoint(1, []uint64{dtOnOffLight}, []uint32{uint32(descriptor.ClusterID)}, 2)
			b.endpoint(2, []uint64{dtOnOffLight}, []uint32{uint32(descriptor.ClusterID)}, 1)
			return b
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := &MemoryStore{}
			n, _, _ := testNode(t, st)
			n.apply(wildcard, &tc.b().r, true)
			got := tree(n)
			if tc.want != "" && got != tc.want {
				t.Fatalf("tree %s, want %s", got, tc.want)
			}
			assertAcyclic(t, n)
			// A persisted image of the same lists loads without a cycle.
			reloaded, _, _ := testNode(t, st)
			if r := tree(reloaded); r != got {
				t.Fatalf("reloaded tree %s, want %s", r, got)
			}
			assertAcyclic(t, reloaded)
			n.apply(wildcard, &(&report{}).attr(0, descriptor.ClusterID, descriptor.AttrPartsList, listNode(), 9).r, true)
			if got := tree(n); got != "0:0x16:-" {
				t.Fatalf("tree after the root's empty list %s", got)
			}
			if err := reloaded.Erase(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// assertAcyclic fails when an endpoint's owner chain does not reach the
// root within the number of endpoints.
func assertAcyclic(t *testing.T, n *Node) {
	t.Helper()
	eps := n.Endpoints()
	for _, ep := range eps {
		steps := 0
		for o := ep.Owner(); o != nil; o = o.Owner() {
			steps++
			if steps > len(eps) || o == ep {
				t.Fatalf("endpoint %d is its own ancestor: %s", ep.Number(), tree(n))
			}
		}
	}
}

// TestStructureWalksEndOnACycle: heldBelow and eraseBelow visit each endpoint
// once even when the children links form a cycle.
func TestStructureWalksEndOnACycle(t *testing.T) {
	t.Parallel()
	n, _, _ := testNode(t, &MemoryStore{})
	n.apply(wildcard, &bridge(1).r, true)
	n.mu.Lock()
	defer n.mu.Unlock()
	root, agg := n.s.endpoints[0], n.s.endpoints[1]
	agg.children = append(agg.children, root)
	held := n.s.heldBelow(root, map[datatype.EndpointNumber]bool{1: true, 2: true}, map[*Endpoint]*heldEndpoints{})
	if held.count != 2 || !slices.Equal(held.first, []datatype.EndpointNumber{1, 2}) {
		t.Fatalf("held %+v", held)
	}
	n.s.eraseBelow(agg)
	if len(n.s.endpoints) != 0 {
		t.Fatalf("endpoints left %d", len(n.s.endpoints))
	}
}
