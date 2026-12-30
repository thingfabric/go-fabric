// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020 Project CHIP Authors, Apache-2.0.

package endpoint

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// rootEndpointWith builds the root endpoint (ID 0) carrying servers as its
// published cluster set — the shape [Bridge.AttachRootClusters] produces in
// production. The set has to be published rather than assigned, so tests
// cannot build it in a composite literal.
func rootEndpointWith(servers ...contract.ClusterServer) *Endpoint {
	ep := &Endpoint{Version: versiontest.Profile(), ID: 0}
	ep.PublishClusterServers(servers)
	return ep
}

// --- fakeServerFull ---

// fakeServerFull is a richer fake than fakeServer (materialize_test.go):
// every Read/Write/Invoke response is configurable so dispatcher
// status-mapping paths can be exercised.
type fakeServerFull struct {
	id         uint32
	readVal    any
	readOK     bool
	writeErr   error
	written    []any
	invokeResp any
	invokeErr  error
	reportable []datatype.AttributeID
}

func (s *fakeServerFull) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return s.readVal, s.readOK
}

func (s *fakeServerFull) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	s.written = append(s.written, value)
	if err := s.writeErr; err != nil {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

func (s *fakeServerFull) MatterInvoke(_ context.Context, _ datatype.CommandID, _ any) (any, error) {
	return s.invokeResp, s.invokeErr
}

// MatterDescribe implements [contract.ClusterServer].
func (s *fakeServerFull) MatterDescribe() contract.ClusterDescription {
	// It serves attributes 0x0000, 0x0001 and 0x0010 whatever the cluster, and the
	// ones it reports.
	d := paritytest.Describe(datatype.ClusterID(s.id), append([]datatype.AttributeID{0x0000, 0x0001, 0x0010}, s.reportable...)...)
	d.Reportable = s.reportable
	return d
}

// Compile-time assertion: fakeServerFull satisfies contract.ClusterServer.
var _ contract.ClusterServer = (*fakeServerFull)(nil)

// --- fullSource ---

// fullSource is a contract.EndpointSource backed by a slice of *fakeServerFull.
type fullSource struct{ servers []*fakeServerFull }

func (f fullSource) MatterDeviceType() datatype.DeviceTypeID { return 0x010A }
func (f fullSource) MatterClusterServers() []contract.ClusterServer {
	out := make([]contract.ClusterServer, len(f.servers))
	for i, s := range f.servers {
		out[i] = s
	}
	return out
}

// Compile-time assertion: fullSource satisfies contract.EndpointSource.
var _ contract.EndpointSource = fullSource{}

// --- globalAttrServer ---

// globalAttrServer is a cluster server that returns distinct values for
// FeatureMap vs ClusterRevision so wildcard-attribute expansion can be verified.
type globalAttrServer struct{ id uint32 }

func (s *globalAttrServer) MatterRead(ctx context.Context, attr datatype.AttributeID) (any, bool) {
	switch attr {
	case spec.AttrFeatureMap:
		return uint32(0x42), true
	case spec.AttrClusterRevision:
		return uint16(7), true
	}
	return nil, false
}

func (s *globalAttrServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return nil, errors.New("read-only")
}

func (s *globalAttrServer) MatterInvoke(_ context.Context, _ datatype.CommandID, _ any) (any, error) {
	return nil, errors.New("no commands")
}

// MatterDescribe implements [contract.ClusterServer].
func (s *globalAttrServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         datatype.ClusterID(s.id),
		Reportable: nil,
	}
}

// Compile-time assertion: globalAttrServer satisfies contract.ClusterServer.
var _ contract.ClusterServer = (*globalAttrServer)(nil)

// singleServerSource is a contract.EndpointSource backed by one globalAttrServer.
type singleServerSource struct{ srv *globalAttrServer }

func (f singleServerSource) MatterDeviceType() datatype.DeviceTypeID { return 0x010A }
func (f singleServerSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{f.srv}
}

// Compile-time assertion: singleServerSource satisfies contract.EndpointSource.
var _ contract.EndpointSource = singleServerSource{}

// --- topology helpers ---

// makeTopology builds a Topology with a synthetic root endpoint (ID=0),
// an aggregator endpoint (ID=1), followed by the supplied bridged endpoints.
func makeTopology(endpoints ...*Endpoint) *Topology {
	eps := make([]*Endpoint, 0, 2+len(endpoints))
	eps = append(
		eps,
		&Endpoint{Version: versiontest.Profile(), ID: 0},                                       // root
		&Endpoint{Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}, // aggregator — nothing published → UnsupportedCluster on wildcard
	)
	eps = append(eps, endpoints...)
	return &Topology{Version: versiontest.Profile(), Endpoints: eps, VendorID: 0xFFF1, ProductID: 0x8000}
}

// makeEndpointFull returns a bridged Endpoint whose cluster servers are
// the supplied *fakeServerFull instances.
func makeEndpointFull(id uint16, servers ...*fakeServerFull) *Endpoint {
	return &Endpoint{
		Version: versiontest.Profile(),
		ID:      datatype.EndpointNumber(id),
		Source:  fullSource{servers: servers},
	}
}

// --- concrete path helpers ---

func concreteAttrPath(epID datatype.EndpointNumber, clusterID datatype.ClusterID, attrID datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{
		Endpoint:     epID,
		Cluster:      clusterID,
		Attribute:    attrID,
		HasEndpoint:  true,
		HasCluster:   true,
		HasAttribute: true,
	}
}

func concreteCmdPath(epID datatype.EndpointNumber, clusterID datatype.ClusterID, cmdID datatype.CommandID) im.ConcreteCommandPath {
	return im.ConcreteCommandPath{
		Endpoint: epID,
		Cluster:  clusterID,
		Command:  cmdID,
	}
}

func makeConcretePath(ep datatype.EndpointNumber, clusterID datatype.ClusterID, attr datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{
		Endpoint: ep, HasEndpoint: true,
		Cluster: clusterID, HasCluster: true,
		Attribute: attr, HasAttribute: true,
	}
}

// =============================================================================
// Construction & dispatcher contract
// =============================================================================

// TestNewTopologyDispatcher_NilReturnsNil verifies that a nil topology produces a nil dispatcher.
func TestNewTopologyDispatcher_NilReturnsNil(t *testing.T) {
	t.Parallel()
	if got := NewTopologyDispatcher(nil); got != nil {
		t.Errorf("NewTopologyDispatcher(nil) = %v, want nil", got)
	}
}

// =============================================================================
// Read happy path + concrete
// =============================================================================

// TestRead_ConcreteHit verifies that a concrete read on a known endpoint/cluster returns 1 result with the value and StatusSuccess.
func TestRead_ConcreteHit(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, readVal: uint8(1), readOK: true}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Read(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0000))
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	r := results[0]
	if r.Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess", r.Status)
	}
	if r.Value.Value != uint8(1) {
		t.Errorf("value = %v, want uint8(1)", r.Value.Value)
	}
}

// TestRead_UnknownEndpoint verifies that reading endpoint 99 (non-existent) returns 1 result with StatusUnsupportedEndpoint.
func TestRead_UnknownEndpoint(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(makeTopology())
	results := d.Read(context.Background(), contract.InternalSubject(), concreteAttrPath(99, 0x0006, 0x0000))
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusUnsupportedEndpoint {
		t.Errorf("status = %v, want StatusUnsupportedEndpoint", results[0].Status)
	}
}

// TestRead_UnknownCluster verifies that requesting an absent cluster returns StatusUnsupportedCluster.
func TestRead_UnknownCluster(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Read(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0008, 0x0000)) // cluster 0x0008 absent
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusUnsupportedCluster {
		t.Errorf("status = %v, want StatusUnsupportedCluster", results[0].Status)
	}
}

// TestRead_AttributeNotImplemented verifies that a read of an attribute the
// server does not list answers StatusUnsupportedAttribute.
func TestRead_AttributeNotImplemented(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, readOK: false}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Read(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0042))
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusUnsupportedAttribute {
		t.Errorf("status = %v, want StatusUnsupportedAttribute", results[0].Status)
	}
}

// TestRead_NullValueSurfaces verifies that (nil, true) from a cluster server surfaces as AttributeValue{IsNull:true} + StatusSuccess.
func TestRead_NullValueSurfaces(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, readVal: nil, readOK: true}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Read(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0000))
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	r := results[0]
	if r.Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess", r.Status)
	}
	if !r.Value.IsNull {
		t.Error("Value.IsNull = false, want true")
	}
	if r.Value.Value != nil {
		t.Errorf("Value.Value = %v, want nil", r.Value.Value)
	}
}

// =============================================================================
// Read wildcards
// =============================================================================

// TestRead_WildcardEndpointFansOut verifies that HasEndpoint=false returns
// one result per endpoint that has the cluster.
func TestRead_WildcardEndpointFansOut(t *testing.T) {
	t.Parallel()
	srv1 := &fakeServerFull{id: 0x0006, readVal: uint8(0), readOK: true}
	srv2 := &fakeServerFull{id: 0x0006, readVal: uint8(1), readOK: true}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv1), makeEndpointFull(3, srv2)))
	path := im.ConcreteAttributePath{
		Cluster:      0x0006,
		Attribute:    0x0000,
		HasEndpoint:  false, // wildcard
		HasCluster:   true,
		HasAttribute: true,
	}
	results := d.Read(context.Background(), contract.InternalSubject(), path)

	// Wildcard endpoint expansion (Matter §8.2.1.6): the generator
	// emits paths ONLY for endpoints where the requested cluster
	// actually exists. Endpoints without the cluster — root (no
	// 0x0006), aggregator (no 0x0006 on the bare fake) — are
	// SILENTLY SKIPPED, not surfaced as UnsupportedCluster. chip-tool
	// ends a read with the error of any status it is reported
	// (OnAttributeData, `mError = error`,
	// examples/chip-tool/commands/clusters/ReportCommand.h:35-46 at
	// 043d5633), so one for an endpoint that simply does not match the
	// path would fail the command. Concrete endpoint addressing keeps the
	// explicit UnsupportedCluster surface — separate test path.
	if len(results) != 2 {
		t.Fatalf("want 2 results (only bridged eps with cluster), got %d", len(results))
	}
	for i, r := range results {
		if r.Status != contract.StatusSuccess {
			t.Errorf("bridged result[%d] status = %v, want StatusSuccess", i, r.Status)
		}
	}
}

// TestRead_WildcardClusterFansOut verifies that HasCluster=false returns one result per cluster server on the endpoint.
func TestRead_WildcardClusterFansOut(t *testing.T) {
	t.Parallel()
	srv1 := &fakeServerFull{id: 0x0006, readVal: uint8(0), readOK: true}
	srv2 := &fakeServerFull{id: 0x0008, readVal: uint8(5), readOK: true}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv1, srv2)))
	path := im.ConcreteAttributePath{
		Endpoint:     2,
		Attribute:    0x0000,
		HasEndpoint:  true,
		HasCluster:   false, // wildcard
		HasAttribute: true,
	}
	results := d.Read(context.Background(), contract.InternalSubject(), path)
	// The wildcard also reaches Identify, the Descriptor and
	// BridgedDeviceBasicInformation of the bridged endpoint; the two
	// source clusters each answer once.
	var fromSource int
	for i, r := range results {
		if r.Path.Cluster != 0x0006 && r.Path.Cluster != 0x0008 {
			continue
		}
		fromSource++
		if r.Status != contract.StatusSuccess {
			t.Errorf("result[%d] status = %v, want StatusSuccess", i, r.Status)
		}
	}
	if fromSource != 2 {
		t.Fatalf("want 2 results from the source clusters (one per cluster), got %d of %d", fromSource, len(results))
	}
}

// TestRead_WildcardAttributeReturnsGlobals verifies that HasAttribute=false expands to FeatureMap (0xFFFC) and ClusterRevision (0xFFFD).
func TestRead_WildcardAttributeReturnsGlobals(t *testing.T) {
	t.Parallel()
	ep := &Endpoint{
		Version: versiontest.Profile(),
		ID:      2,
		Source:  singleServerSource{srv: &globalAttrServer{id: 0x0006}},
	}
	d := NewTopologyDispatcher(makeTopology(ep))
	path := im.ConcreteAttributePath{
		Endpoint:     2,
		Cluster:      0x0006,
		HasEndpoint:  true,
		HasCluster:   true,
		HasAttribute: false, // wildcard
	}
	results := d.Read(context.Background(), contract.InternalSubject(), path)
	// Five global attributes the wildcard expansion advertises:
	// GeneratedCommandList, AcceptedCommandList, AttributeList,
	// FeatureMap, ClusterRevision. EventList (0xFFFA) is left out: it is
	// deprecated (matter.js event-list.element.ts:12 at 2fc8945be,
	// `EventList = Attribute(…)` with conformance "D").
	if len(results) != 5 {
		t.Fatalf("want 5 results (Matter 1.3 global-attribute set, EventList suppressed), got %d", len(results))
	}
	byAttr := make(map[uint32]im.ReadResult, 5)
	for _, r := range results {
		byAttr[uint32(r.Path.Attribute)] = r
	}
	if r, ok := byAttr[uint32(spec.AttrFeatureMap)]; !ok {
		t.Error("missing FeatureMap result")
	} else if r.Value.Value != uint32(0x42) {
		t.Errorf("FeatureMap value = %v, want uint32(0x42)", r.Value.Value)
	}
	if r, ok := byAttr[uint32(spec.AttrClusterRevision)]; !ok {
		t.Error("missing ClusterRevision result")
	} else if r.Value.Value != uint16(7) {
		t.Errorf("ClusterRevision value = %v, want uint16(7)", r.Value.Value)
	}
	for _, id := range []datatype.AttributeID{
		spec.AttrAttributeList,
		spec.AttrAcceptedCommandList,
		spec.AttrGeneratedCommandList,
	} {
		if r, ok := byAttr[uint32(id)]; !ok {
			t.Errorf("missing global 0x%04X", id)
		} else if r.Status != contract.StatusSuccess {
			t.Errorf("global 0x%04X status = %v, want Success", id, r.Status)
		}
	}
	// EventList (0xFFFA) must not appear in the wildcard expansion: it is
	// deprecated, and the dispatcher synthesises none.
	if _, present := byAttr[uint32(spec.AttrEventList)]; present {
		t.Error("EventList (0xFFFA) should be omitted from wildcard expansion: it is deprecated")
	}
}

// TestRead_WildcardAttribute_GlobalsOnlyInModelOrder: a wildcard read of a
// cluster that lists no attribute of its own reports the globals in the
// order of the cluster model's members (im.CompareAttributeIDs), the order
// a priming report and a change report use for the same cluster. matter.js
// builds every cluster's attribute list in Scope.membersOf order, a
// globals-only cluster's included
// (packages/node/src/node/integration/ProtocolService.ts:450-524 at
// 2fc8945be); DiagnosticLogs (0x0032) is one, OnOff served without a lister
// another.
func TestRead_WildcardAttribute_GlobalsOnlyInModelOrder(t *testing.T) {
	t.Parallel()
	want := []uint32{
		uint32(spec.AttrClusterRevision),
		uint32(spec.AttrFeatureMap),
		uint32(spec.AttrAttributeList),
		uint32(spec.AttrAcceptedCommandList),
		uint32(spec.AttrGeneratedCommandList),
	}
	for _, clusterID := range []uint32{0x0032, 0x0006} {
		ep := &Endpoint{Version: versiontest.Profile(), ID: 2, Source: singleServerSource{srv: &globalAttrServer{id: clusterID}}}
		d := NewTopologyDispatcher(makeTopology(ep))
		results := d.Read(context.Background(), contract.InternalSubject(), im.ConcreteAttributePath{Endpoint: 2, Cluster: datatype.ClusterID(clusterID), HasEndpoint: true, HasCluster: true})
		got := make([]uint32, len(results))
		for i, r := range results {
			got[i] = uint32(r.Path.Attribute)
		}
		if !slices.Equal(got, want) {
			t.Errorf("cluster 0x%04X: attributes %#x, want %#x", clusterID, got, want)
		}
		if !slices.IsSortedFunc(got, func(a, b uint32) int {
			return im.CompareAttributeIDs(versiontest.Profile(), datatype.ClusterID(clusterID), datatype.AttributeID(a), datatype.AttributeID(b))
		}) {
			t.Errorf("cluster 0x%04X: attributes %#x not in im.CompareAttributeIDs order", clusterID, got)
		}
	}
}

// listingAttrServer is a globalAttrServer whose description lists two
// cluster-specific attributes (0x0000 OnOff, 0x4001 OnTime). Used to
// verify that a wildcard-attribute Read fans out to the listed attributes
// plus the global ones — in im.CompareAttributeIDs order, no duplicates.
type listingAttrServer struct {
	globalAttrServer
	attrs []datatype.AttributeID
}

// MatterDescribe implements [contract.ClusterServer].
func (s *listingAttrServer) MatterDescribe() contract.ClusterDescription {
	d := s.globalAttrServer.MatterDescribe()
	d.Attributes = s.attrs
	return d
}

func (s *listingAttrServer) MatterRead(ctx context.Context, attr datatype.AttributeID) (any, bool) {
	switch attr {
	case 0x0000:
		return false, true
	case 0x4001:
		return uint16(0), true
	}
	return s.globalAttrServer.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
}

// listingSource is a contract.EndpointSource backed by one listingAttrServer.
type listingSource struct{ srv *listingAttrServer }

func (f listingSource) MatterDeviceType() datatype.DeviceTypeID { return 0x010A }
func (f listingSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{f.srv}
}

// TestRead_WildcardAttribute_ListerWithoutGlobalsStillGetsThem locks the
// dispatcher's responsibility for synthesising the Matter §7.13 global
// attributes on every cluster, even when the server's description lists
// only its cluster-specific surface. Per-cluster servers do NOT need to
// list FeatureMap (0xFFFC) and ClusterRevision (0xFFFD) among their own
// Attributes — the dispatcher adds them.
// A new cluster server that omits the globals is therefore not a parity
// bug; this test fails if a future refactor accidentally drops the
// universal seed.
func TestRead_WildcardAttribute_ListerWithoutGlobalsStillGetsThem(t *testing.T) {
	t.Parallel()
	srv := &listingAttrServer{
		id: 0x0006,
		// Cluster-specific attributes only; NO global IDs.
		attrs: []datatype.AttributeID{0x0000, 0x4001},
	}
	ep := &Endpoint{Version: versiontest.Profile(), ID: 2, Source: listingSource{srv: srv}}
	d := NewTopologyDispatcher(makeTopology(ep))
	path := im.ConcreteAttributePath{
		Endpoint:     2,
		Cluster:      0x0006,
		HasEndpoint:  true,
		HasCluster:   true,
		HasAttribute: false,
	}
	results := d.Read(context.Background(), contract.InternalSubject(), path)
	byAttr := make(map[uint32]bool, len(results))
	for _, r := range results {
		byAttr[uint32(r.Path.Attribute)] = true
	}
	// Cluster-side attributes survive the merge.
	for _, want := range []uint32{0x0000, 0x4001} {
		if !byAttr[want] {
			t.Errorf("missing cluster attribute 0x%04X from wildcard expansion", want)
		}
	}
	// Dispatcher must synthesise FeatureMap + ClusterRevision even
	// though the lister omits them.
	for _, want := range []datatype.AttributeID{spec.AttrFeatureMap, spec.AttrClusterRevision} {
		if !byAttr[uint32(want)] {
			t.Errorf("dispatcher must seed global 0x%04X regardless of lister contents", want)
		}
	}
}

func TestRead_WildcardAttribute_ListerExpands(t *testing.T) {
	t.Parallel()
	srv := &listingAttrServer{
		id: 0x0006,
		// Include 0xFFFC (FeatureMap) on purpose — the dispatcher must
		// dedupe globals so we don't get two FeatureMap results.
		attrs: []datatype.AttributeID{0x4001, 0x0000, spec.AttrFeatureMap},
	}
	ep := &Endpoint{Version: versiontest.Profile(), ID: 2, Source: listingSource{srv: srv}}
	d := NewTopologyDispatcher(makeTopology(ep))
	path := im.ConcreteAttributePath{
		Endpoint:     2,
		Cluster:      0x0006,
		HasEndpoint:  true,
		HasCluster:   true,
		HasAttribute: false,
	}
	results := d.Read(context.Background(), contract.InternalSubject(), path)
	// Two cluster attributes (OnOff 0x0000, OnTime 0x4001) plus the five
	// global ones of Matter §7.13 (FeatureMap supplied by the
	// lister is deduped against the dispatcher-injected one). FeatureMap
	// in `attrs` exercises the de-dup contract; the dispatcher must not
	// produce two FeatureMap rows. EventList (0xFFFA) is absent: it is
	// deprecated.
	if len(results) != 7 {
		t.Fatalf("want 7 results (2 cluster attrs + 5 Matter-1.3 globals, deduped, no EventList), got %d", len(results))
	}
	// In matter.js's order of OnOff's members (im.CompareAttributeIDs):
	// ClusterRevision, FeatureMap, the cluster's own attributes, then the
	// global lists. matter.js builds a cluster's attribute list in the order
	// of `supervisor.membersOf` (ProtocolService.ts:450-524 at 2fc8945be).
	want := []uint32{
		uint32(spec.AttrClusterRevision),
		uint32(spec.AttrFeatureMap),
		0x0000, 0x4001,
		uint32(spec.AttrAttributeList),
		uint32(spec.AttrAcceptedCommandList),
		uint32(spec.AttrGeneratedCommandList),
	}
	for i, r := range results {
		if r.Path.Attribute != datatype.AttributeID(want[i]) {
			t.Errorf("result[%d].Attribute = 0x%04X, want 0x%04X (matter.js's order)", i, r.Path.Attribute, want[i])
		}
	}
}

// TestRead_WildcardEndpointSkipsEndpointsWithoutCluster verifies the
// Matter §8.2.1.6 wildcard semantics: endpoints that don't host the
// requested cluster are silently skipped, not surfaced as
// UnsupportedCluster. The root (ID=0) and aggregator (ID=1) in the
// fixture topology carry no cluster servers — wildcard-endpoint reads
// for a cluster only the bridged endpoints carry must NOT emit a
// stray UnsupportedCluster entry: chip-tool ends a read with the error of
// any status it is reported (OnAttributeData, `mError = error`,
// examples/chip-tool/commands/clusters/ReportCommand.h:35-46 at 043d5633).
func TestRead_WildcardEndpointSkipsEndpointsWithoutCluster(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, readVal: uint8(0), readOK: true}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv))) // root(0) + aggregator(1) + ep2
	path := im.ConcreteAttributePath{
		Cluster:      0x0006,
		Attribute:    0x0000,
		HasEndpoint:  false, // wildcard
		HasCluster:   true,
		HasAttribute: true,
	}
	results := d.Read(context.Background(), contract.InternalSubject(), path)
	// Expected: only ep2 returns a result. Root + aggregator skipped.
	if len(results) != 1 {
		t.Fatalf("want 1 result (only ep2 with cluster), got %d", len(results))
	}
	if results[0].Path.Endpoint != 2 || results[0].Status != contract.StatusSuccess {
		t.Errorf("result[0] = (ep=%d status=%v), want (ep=2 Success)",
			results[0].Path.Endpoint, results[0].Status)
	}
}

// TestRead_ConcreteEndpointReturnsUnsupportedCluster verifies that
// CONCRETE endpoint addressing (operator names the EP explicitly)
// still returns UnsupportedCluster when the cluster is absent — only
// wildcard expansion does the silent skip. Without this surface, a
// caller who typo'd a cluster ID would see an empty success reply
// instead of an explicit error.
func TestRead_ConcreteEndpointReturnsUnsupportedCluster(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, readVal: uint8(0), readOK: true}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	path := im.ConcreteAttributePath{
		Endpoint:     2,
		Cluster:      0x0099, // not present on ep2
		Attribute:    0x0000,
		HasEndpoint:  true,
		HasCluster:   true,
		HasAttribute: true,
	}
	results := d.Read(context.Background(), contract.InternalSubject(), path)
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusUnsupportedCluster {
		t.Errorf("status = %v, want UnsupportedCluster", results[0].Status)
	}
}

// =============================================================================
// Write status mapping
// =============================================================================

// TestWrite_Success verifies that a nil write error produces StatusSuccess.
func TestWrite_Success(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, writeErr: nil}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0001), im.AttributeValue{Value: uint8(1)})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess", results[0].Status)
	}
}

// TestWrite_ReadOnlyMapsToUnsupportedWrite verifies that a typed
// UNSUPPORTED_WRITE error answers StatusUnsupportedWrite.
func TestWrite_ReadOnlyMapsToUnsupportedWrite(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, writeErr: spec.Errorf(contract.StatusUnsupportedWrite, "foo: read-only error")}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0001), im.AttributeValue{Value: uint8(1)})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusUnsupportedWrite {
		t.Errorf("status = %v, want StatusUnsupportedWrite", results[0].Status)
	}
}

// TestWrite_UnknownAttributeMaps verifies that a write to an attribute the
// server does not list answers StatusUnsupportedAttribute.
func TestWrite_UnknownAttributeMaps(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, writeErr: spec.Errorf(contract.StatusUnsupportedAttribute, "unknown attribute 0xFEED")}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0xFEED), im.AttributeValue{Value: uint8(0)})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusUnsupportedAttribute {
		t.Errorf("status = %v, want StatusUnsupportedAttribute", results[0].Status)
	}
}

// TestWrite_ConstraintMaps verifies that a typed CONSTRAINT_ERROR error
// answers StatusConstraintError.
func TestWrite_ConstraintMaps(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, writeErr: spec.Errorf(contract.StatusConstraintError, "constraint violation: too small")}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0010), im.AttributeValue{Value: uint8(0)})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusConstraintError {
		t.Errorf("status = %v, want StatusConstraintError", results[0].Status)
	}
}

// TestWrite_GenericErrorMapsToFailure verifies that an unrecognised error maps to StatusFailure.
func TestWrite_GenericErrorMapsToFailure(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, writeErr: errors.New("kaboom")}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0010), im.AttributeValue{Value: uint8(0)})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusFailure {
		t.Errorf("status = %v, want StatusFailure", results[0].Status)
	}
}

// =============================================================================
// Invoke status mapping
// =============================================================================

// TestInvoke_SuccessAndUnknownCommand is table-driven across success, the
// typed UnsupportedCommand and ConstraintError, and Failure for an error that
// carries no status, whatever its wording; it also locks the endpoint and
// cluster resolution rules.
func TestInvoke_SuccessAndUnknownCommand(t *testing.T) {
	t.Parallel()

	type invokeCase struct {
		name       string
		invokeResp any
		invokeErr  error
		wantStatus contract.Status
	}
	cases := []invokeCase{
		{
			name:       "success with response passthrough",
			invokeResp: struct{ V uint8 }{V: 42},
			invokeErr:  nil,
			wantStatus: contract.StatusSuccess,
		},
		{
			name:       "unknown command typed",
			invokeResp: nil,
			invokeErr:  im.UnsupportedCommandf("unknown command 0xFE"),
			wantStatus: contract.StatusUnsupportedCommand,
		},
		{
			name:       "unknown command wording alone",
			invokeResp: nil,
			invokeErr:  errors.New("unknown command 0xFE"),
			wantStatus: contract.StatusFailure,
		},
		{
			name:       "constraint error typed",
			invokeResp: nil,
			invokeErr:  spec.Errorf(contract.StatusConstraintError, "constraint: value out of range"),
			wantStatus: contract.StatusConstraintError,
		},
		{
			name:       "constraint wording alone",
			invokeResp: nil,
			invokeErr:  errors.New("constraint: value out of range"),
			wantStatus: contract.StatusFailure,
		},
		{
			name:       "generic failure",
			invokeResp: nil,
			invokeErr:  errors.New("kaboom"),
			wantStatus: contract.StatusFailure,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := &fakeServerFull{
				id:         0x0006,
				invokeResp: tc.invokeResp,
				invokeErr:  tc.invokeErr,
			}
			d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
			result := d.Invoke(context.Background(), contract.InternalSubject(), concreteCmdPath(2, 0x0006, 0x00), nil)
			if result.Status != tc.wantStatus {
				t.Errorf("status = %v, want %v", result.Status, tc.wantStatus)
			}
			if tc.invokeErr == nil && result.Response != tc.invokeResp {
				t.Errorf("response = %v, want %v", result.Response, tc.invokeResp)
			}
		})
	}

	// Endpoint/cluster resolution rules for Invoke.
	srv := &fakeServerFull{id: 0x0006, invokeErr: nil}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))

	// A path without an endpoint is an im.WildcardCommandPath, which
	// Invoke does not take: it runs through InvokeAuthorized.

	t.Run("endpoint not found returns UnsupportedEndpoint", func(t *testing.T) {
		t.Parallel()
		result := d.Invoke(context.Background(), contract.InternalSubject(), concreteCmdPath(99, 0x0006, 0x00), nil)
		if result.Status != contract.StatusUnsupportedEndpoint {
			t.Errorf("status = %v, want StatusUnsupportedEndpoint", result.Status)
		}
	})

	t.Run("cluster not found returns UnsupportedCluster", func(t *testing.T) {
		t.Parallel()
		result := d.Invoke(context.Background(), contract.InternalSubject(), concreteCmdPath(2, 0x0008, 0x00), nil) // cluster 0x0008 absent
		if result.Status != contract.StatusUnsupportedCluster {
			t.Errorf("status = %v, want StatusUnsupportedCluster", result.Status)
		}
	})
}

// =============================================================================
// StatusCodeError typed dispatch
// =============================================================================

// typedStatusError is a minimal im.StatusCodeError implementation for tests.
type typedStatusError struct {
	code contract.Status
	msg  string
}

func (e typedStatusError) Error() string                     { return e.msg }
func (e typedStatusError) MatterStatusCode() contract.Status { return e.code }

// Compile-time assertion: typedStatusError satisfies im.StatusCodeError.
var _ im.StatusCodeError = typedStatusError{}

// TestWrite_TypedStatusCodeError_TakesPriority verifies that when a
// cluster-server Write error implements im.StatusCodeError, the typed status
// code is the answer, whatever the error's text says.
func TestWrite_TypedStatusCodeError_TakesPriority(t *testing.T) {
	t.Parallel()

	// The text names no status; the code alone decides.
	typedErr := typedStatusError{
		code: contract.StatusDataVersionMismatch,
		msg:  "nothing matches the old heuristic strings",
	}
	srv := &fakeServerFull{id: 0x0006, writeErr: typedErr}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))

	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0010), im.AttributeValue{Value: uint8(0)})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusDataVersionMismatch {
		t.Errorf("Write status = %v, want StatusDataVersionMismatch (typed error code)", results[0].Status)
	}
}

// TestInvoke_TypedStatusCodeError_TakesPriority verifies the same typed-first
// behaviour for Invoke dispatch.
func TestInvoke_TypedStatusCodeError_TakesPriority(t *testing.T) {
	t.Parallel()

	typedErr := typedStatusError{
		code: contract.StatusBusy,
		msg:  "nothing matches the old heuristic strings",
	}
	srv := &fakeServerFull{id: 0x0006, invokeErr: typedErr}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))

	result := d.Invoke(context.Background(), contract.InternalSubject(), concreteCmdPath(2, 0x0006, 0x00), nil)
	if result.Status != contract.StatusBusy {
		t.Errorf("Invoke status = %v, want StatusBusy (typed error code)", result.Status)
	}
}

// TestWrite_TypedStatusCodeError_WrappedInFmt verifies that a typed error
// wrapped with fmt.Errorf is still resolved via errors.As (not string match).
func TestWrite_TypedStatusCodeError_WrappedInFmt(t *testing.T) {
	t.Parallel()
	typedErr := typedStatusError{
		code: contract.StatusResourceExhausted,
		msg:  "resource exhausted by typed error",
	}
	// Wrap the typed error — errors.As must unwrap and find the StatusCodeError.
	wrapped := fmt.Errorf("write failed: %w", typedErr)

	srv := &fakeServerFull{id: 0x0006, writeErr: wrapped}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0010), im.AttributeValue{Value: uint8(0)})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusResourceExhausted {
		t.Errorf("Write status (wrapped typed error) = %v, want StatusResourceExhausted", results[0].Status)
	}
}

// =============================================================================
// Write: additional status paths
// =============================================================================

// TestWrite_UnsupportedEndpoint verifies that Write returns UnsupportedEndpoint
// when the endpoint does not exist.
func TestWrite_UnsupportedEndpoint(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	// Endpoint 99 does not exist.
	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(99, 0x0006, 0x0001), im.AttributeValue{Value: uint8(0)})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusUnsupportedEndpoint {
		t.Errorf("status = %v, want StatusUnsupportedEndpoint", results[0].Status)
	}
}

// TestWrite_UnsupportedCluster verifies that Write returns UnsupportedCluster
// when the cluster does not exist on the endpoint.
func TestWrite_UnsupportedCluster(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	// Cluster 0xDEAD is not on endpoint 2.
	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0xDEAD, 0x0001), im.AttributeValue{Value: uint8(0)})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusUnsupportedCluster {
		t.Errorf("status = %v, want StatusUnsupportedCluster", results[0].Status)
	}
}

// TestWrite_IsNull verifies that a write of an AttributeValue with IsNull=true
// answers SUCCESS (the writeOne nil-coerce branch); what MatterWrite is handed
// is not asserted.
func TestWrite_IsNull(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0001), im.AttributeValue{IsNull: true, Value: "not nil"})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusSuccess {
		t.Errorf("IsNull write: status = %v, want StatusSuccess", results[0].Status)
	}
	if len(srv.written) != 1 || srv.written[0] != nil {
		t.Errorf("the server was handed %#v, want one nil", srv.written)
	}
}

// TestWriteErrorStatus_WordingIsNoStatus verifies that the dispatcher reads
// no status out of an error's text: a plain error whose message names a
// status answers FAILURE, the same error typed answers its status (ADR
// 0026 principle 8).
func TestWriteErrorStatus_WordingIsNoStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want contract.Status
	}{
		{errors.New("resource exhausted: ACL entries full"), contract.StatusFailure},
		{errors.New("foo: read-only error"), contract.StatusFailure},
		{errors.New("unknown attribute 0xFEED"), contract.StatusFailure},
		{errors.New("constraint violation: too small"), contract.StatusFailure},
		{spec.Errorf(contract.StatusResourceExhausted, "resource exhausted: ACL entries full"), contract.StatusResourceExhausted},
		{fmt.Errorf("wrapped: %w", spec.Errorf(contract.StatusResourceExhausted, "ACL entries full")), contract.StatusResourceExhausted},
	} {
		srv := &fakeServerFull{id: 0x0006, writeErr: tc.err}
		d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
		results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0001), im.AttributeValue{Value: uint8(0)})
		if len(results) != 1 {
			t.Fatalf("want 1 result, got %d", len(results))
		}
		if results[0].Status != tc.want {
			t.Errorf("%q: status = %v, want %v", tc.err, results[0].Status, tc.want)
		}
	}
}

// =============================================================================
// Invoke: additional status paths
// =============================================================================

// TestInvokeErrorStatus_Nil verifies that an Invoke whose server returns no
// error answers StatusSuccess.
func TestInvokeErrorStatus_Nil(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, invokeErr: nil, invokeResp: struct{}{}}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	r := d.Invoke(context.Background(), contract.InternalSubject(), concreteCmdPath(2, 0x0006, 0x00), nil)
	if r.Status != contract.StatusSuccess {
		t.Errorf("Invoke nil error: status = %v, want StatusSuccess", r.Status)
	}
}

// TestInvokeErrorStatus_InvalidCommandArgument verifies that a typed
// INVALID_COMMAND error answers StatusInvalidCommand.
func TestInvokeErrorStatus_InvalidCommandArgument(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{
		id:        0x0006,
		invokeErr: spec.Errorf(contract.StatusInvalidCommand, "invalid command argument: key_set_id must not be 0"),
	}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	r := d.Invoke(context.Background(), contract.InternalSubject(), concreteCmdPath(2, 0x0006, 0x00), nil)
	if r.Status != contract.StatusInvalidCommand {
		t.Errorf("status = %v, want StatusInvalidCommand", r.Status)
	}
}

// =============================================================================
// synthesizeGlobalRead: commandLister branches
// =============================================================================

// commandListerServer is a fakeServerFull whose description lists commands
// (AcceptedCommands, GeneratedCommands), which synthesizeGlobalRead answers
// AcceptedCommandList / GeneratedCommandList from.
type commandListerServer struct {
	fakeServerFull
	accepted  []datatype.CommandID
	generated []datatype.CommandID
}

// MatterDescribe implements [contract.ClusterServer].
func (s *commandListerServer) MatterDescribe() contract.ClusterDescription {
	d := s.fakeServerFull.MatterDescribe()
	d.AcceptedCommands = s.accepted
	d.GeneratedCommands = s.generated
	return d
}

// TestSynthesizeGlobalRead_AcceptedCommandList_WithLister verifies that a
// server whose description lists accepted commands returns them (non-empty)
// for spec.AttrAcceptedCommandList.
func TestSynthesizeGlobalRead_AcceptedCommandList_WithLister(t *testing.T) {
	t.Parallel()
	srv := &commandListerServer{
		id: 0x0006, readOK: false,
		accepted:  []datatype.CommandID{0x00, 0x01, 0x02},
		generated: []datatype.CommandID{0x03},
	}
	r := NewTopologyDispatcher(makeTopology()).readOne(context.Background(), &Endpoint{Version: versiontest.Profile()}, srv, makeConcretePath(2, 0x0006, spec.AttrAcceptedCommandList))
	if r.Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess", r.Status)
	}
	cmds, ok := r.Value.Value.([]datatype.CommandID)
	if !ok {
		t.Fatalf("value type = %T, want []datatype.CommandID", r.Value.Value)
	}
	if len(cmds) != 3 {
		t.Errorf("len(cmds) = %d, want 3", len(cmds))
	}
}

// TestSynthesizeGlobalRead_GeneratedCommandList_WithLister verifies the
// generated-commands list path.
func TestSynthesizeGlobalRead_GeneratedCommandList_WithLister(t *testing.T) {
	t.Parallel()
	srv := &commandListerServer{
		id: 0x0006, readOK: false,
		accepted:  []datatype.CommandID{0x00},
		generated: []datatype.CommandID{0x10, 0x11},
	}
	r := NewTopologyDispatcher(makeTopology()).readOne(context.Background(), &Endpoint{Version: versiontest.Profile()}, srv, makeConcretePath(2, 0x0006, spec.AttrGeneratedCommandList))
	if r.Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess", r.Status)
	}
	cmds, ok := r.Value.Value.([]datatype.CommandID)
	if !ok {
		t.Fatalf("value type = %T, want []datatype.CommandID", r.Value.Value)
	}
	if len(cmds) != 2 {
		t.Errorf("len(cmds) = %d, want 2", len(cmds))
	}
}

// TestSynthesizeGlobalRead_EventList_ReturnsUnsupported verifies that
// spec.AttrEventList, which is deprecated, returns StatusUnsupportedAttribute.
func TestSynthesizeGlobalRead_EventList_ReturnsUnsupported(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, readOK: false}
	r := NewTopologyDispatcher(makeTopology()).readOne(context.Background(), &Endpoint{Version: versiontest.Profile()}, srv, makeConcretePath(2, 0x0006, spec.AttrEventList))
	if r.Status != contract.StatusUnsupportedAttribute {
		t.Errorf("status = %v, want StatusUnsupportedAttribute for EventList", r.Status)
	}
}

// TestReadOneListedWithoutValueFails: a listed attribute that is not a
// global and whose server answers (nil, false) is a failed read — FAILURE
// — on a request and without one; an attribute the description leaves out
// stays UNSUPPORTED_ATTRIBUTE.
func TestReadOneListedWithoutValueFails(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0xFFF1_FC40, readOK: false}
	for _, ctx := range []context.Context{context.Background(), contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})} {
		if r := NewTopologyDispatcher(makeTopology()).readOne(ctx, &Endpoint{Version: versiontest.Profile()}, srv, makeConcretePath(2, 0xFFF1_FC40, 0x0010)); r.Status != contract.StatusFailure {
			t.Errorf("listed attribute: status = %v, want FAILURE", r.Status)
		}
		if r := NewTopologyDispatcher(makeTopology()).readOne(ctx, &Endpoint{Version: versiontest.Profile()}, srv, makeConcretePath(2, 0xFFF1_FC40, 0x0020)); r.Status != contract.StatusUnsupportedAttribute {
			t.Errorf("unlisted attribute: status = %v, want UNSUPPORTED_ATTRIBUTE", r.Status)
		}
	}
}

// TestReadOne_SynthesizeGlobal verifies that spec.AttrAcceptedCommandList
// is synthesised when MatterRead returns (nil, false).
func TestReadOne_SynthesizeGlobal(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, readOK: false}
	r := NewTopologyDispatcher(makeTopology()).readOne(context.Background(), &Endpoint{Version: versiontest.Profile()}, srv, makeConcretePath(2, 0x0006, spec.AttrAcceptedCommandList))
	if r.Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess for synthetic global", r.Status)
	}
}

// =============================================================================
// clusterDataVersion
// =============================================================================

// dvServer implements both contract.ClusterServer and contract.ClusterDataVersion.
type dvServer struct {
	id  uint32
	ver uint32
}

func (s *dvServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (s *dvServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (s *dvServer) MatterInvoke(_ context.Context, _ datatype.CommandID, _ any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *dvServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         datatype.ClusterID(s.id),
		Reportable: nil,
	}
}

func (s *dvServer) MatterDataVersion() datatype.DataVersion { return datatype.DataVersion(s.ver) }

var (
	_ contract.ClusterServer      = (*dvServer)(nil)
	_ contract.ClusterDataVersion = (*dvServer)(nil)
)

// dvSource is a contract.EndpointSource that exposes a single dvServer.
type dvSource struct {
	srv *dvServer
}

func (s dvSource) MatterDeviceType() datatype.DeviceTypeID { return 0x010A }
func (s dvSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{s.srv}
}

var _ contract.EndpointSource = dvSource{}

// TestClusterDataVersion_WithVersion verifies that a server implementing
// contract.ClusterDataVersion returns its version.
func TestClusterDataVersion_WithVersion(t *testing.T) {
	t.Parallel()
	srv := &dvServer{id: 0x0006, ver: 42}
	if got := clusterDataVersion(srv); got != 42 {
		t.Errorf("clusterDataVersion = %d, want 42", got)
	}
}

// TestClusterDataVersion_WithoutVersion verifies that a plain server returns 0.
func TestClusterDataVersion_WithoutVersion(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006}
	if got := clusterDataVersion(srv); got != 0 {
		t.Errorf("clusterDataVersion = %d, want 0", got)
	}
}

// =============================================================================
// readOne (scoped-read paths + null-value paths)
// =============================================================================

// fabricScopedServer reads fVal by its reader (readScoped) and readVal
// otherwise (readPlain).
type fabricScopedServer struct {
	id      uint32
	fVal    any
	fOK     bool
	readVal any
	readOK  bool
}

func (s *fabricScopedServer) readPlain(_ datatype.AttributeID) (any, bool) {
	return s.readVal, s.readOK
}

func (s *fabricScopedServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (s *fabricScopedServer) MatterInvoke(_ context.Context, _ datatype.CommandID, _ any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *fabricScopedServer) MatterDescribe() contract.ClusterDescription {
	return paritytest.Describe(datatype.ClusterID(s.id))
}

func (s *fabricScopedServer) readScoped(_ context.Context, _ datatype.AttributeID) (any, bool) {
	return s.fVal, s.fOK
}

// MatterRead implements [contract.ClusterServer]: the read of
// [fabricScopedServer.readScoped] for a reader its value depends on, and
// [fabricScopedServer.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (s *fabricScopedServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, versiontest.Profile(), s.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return s.readPlain(attrID)
}

var _ contract.ClusterServer = (*fabricScopedServer)(nil)

// TestReadOne_FabricScoped_NonNilValue exercises a scoped read (readScoped)
// that answers a non-nil value (StatusSuccess + populated value).
func TestReadOne_FabricScoped_NonNilValue(t *testing.T) {
	t.Parallel()
	srv := &fabricScopedServer{id: 0x0006, fVal: uint8(1), fOK: true}
	r := NewTopologyDispatcher(makeTopology()).readOne(context.Background(), &Endpoint{Version: versiontest.Profile()}, srv, makeConcretePath(2, 0x0006, 0x0000))
	if r.Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess", r.Status)
	}
	if r.Value.Value != uint8(1) {
		t.Errorf("value = %v, want uint8(1)", r.Value.Value)
	}
}

// TestReadOne_FabricScoped_NilValue exercises a scoped read (readScoped) that
// returns (nil, true) — the null attribute path.
func TestReadOne_FabricScoped_NilValue(t *testing.T) {
	t.Parallel()
	srv := &fabricScopedServer{id: 0x0006, fVal: nil, fOK: true}
	r := NewTopologyDispatcher(makeTopology()).readOne(context.Background(), &Endpoint{Version: versiontest.Profile()}, srv, makeConcretePath(2, 0x0006, 0x0000))
	if r.Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess", r.Status)
	}
	if !r.Value.IsNull {
		t.Error("expected IsNull=true for nil fabric-scoped value")
	}
}

// TestReadOne_FabricScoped_FallThrough exercises (nil, false) from the
// scoped read (readScoped): the server's plain read answers.
func TestReadOne_FabricScoped_FallThrough(t *testing.T) {
	t.Parallel()
	srv := &fabricScopedServer{
		id:      0x0006,
		fVal:    nil,
		fOK:     false, // triggers fall-through
		readVal: uint8(7),
		readOK:  true,
	}
	r := NewTopologyDispatcher(makeTopology()).readOne(context.Background(), &Endpoint{Version: versiontest.Profile()}, srv, makeConcretePath(2, 0x0006, 0x0000))
	if r.Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess", r.Status)
	}
	if r.Value.Value != uint8(7) {
		t.Errorf("value = %v, want uint8(7)", r.Value.Value)
	}
}

// TestReadOne_MatterRead_NilValue exercises MatterRead returning (nil, true)
// on a server without a scoped read.
func TestReadOne_MatterRead_NilValue(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, readVal: nil, readOK: true}
	r := NewTopologyDispatcher(makeTopology()).readOne(context.Background(), &Endpoint{Version: versiontest.Profile()}, srv, makeConcretePath(2, 0x0006, 0x0000))
	if r.Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess", r.Status)
	}
	if !r.Value.IsNull {
		t.Error("expected IsNull=true for nil MatterRead value")
	}
}

// =============================================================================
// CurrentDataVersion
// =============================================================================

// TestCurrentDataVersion_ClusterNotFound verifies (0, false) for unknown EP.
func TestCurrentDataVersion_ClusterNotFound(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(makeTopology())
	v, ok := d.CurrentDataVersion(context.Background(), 99, 0x0006)
	if ok || v != 0 {
		t.Errorf("expected (0, false), got (%d, %v)", v, ok)
	}
}

// TestCurrentDataVersion_BridgedStableAcrossCalls verifies that a
// bridged endpoint's DataVersion comes from the endpoint-hosted
// tracker: non-zero, ok=true, and IDENTICAL across calls — regardless
// of what the (per-dispatch throwaway) server instance reports.
// Mirrors matter.js Datasource.ts:763 at 2fc8945be
// (`options.entropy.randomUint32`, drawn when the datasource is built).
func TestCurrentDataVersion_BridgedStableAcrossCalls(t *testing.T) {
	t.Parallel()
	// Server WITHOUT the version interface: the endpoint-hosted tracker
	// answers regardless.
	srv := &fakeServerFull{id: 0x0006}
	d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
	v1, ok := d.CurrentDataVersion(context.Background(), 2, 0x0006)
	if !ok || v1 == 0 {
		t.Fatalf("expected stable non-zero version, got (%d, %v)", v1, ok)
	}
	v2, ok := d.CurrentDataVersion(context.Background(), 2, 0x0006)
	if !ok || v2 != v1 {
		t.Errorf("second call returned (%d, %v), want (%d, true) — version must be stable across dispatches", v2, ok, v1)
	}
}

// TestCurrentDataVersion_BridgedIgnoresInstanceTracker verifies that a
// cluster of a bridged endpoint has a version other than 0 that stays the
// same across calls. The version is the endpoint's: a bridged server may be
// rebuilt per dispatch, and a tracker of its own would start anew each time.
func TestCurrentDataVersion_BridgedIgnoresInstanceTracker(t *testing.T) {
	t.Parallel()
	srv := &dvServer{id: 0x0006, ver: 7}
	ep := &Endpoint{Version: versiontest.Profile(), ID: 2, Source: dvSource{srv: srv}}
	top := &Topology{
		Version: versiontest.Profile(),
		Endpoints: []*Endpoint{
			{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}, ep,
		},
		VendorID: 0xFFF1, ProductID: 0x8000,
	}
	d := NewTopologyDispatcher(top)
	v, ok := d.CurrentDataVersion(context.Background(), 2, 0x0006)
	if !ok || v == 0 {
		t.Fatalf("expected endpoint-hosted version, got (%d, %v)", v, ok)
	}
	v2, _ := d.CurrentDataVersion(context.Background(), 2, 0x0006)
	if v2 != v {
		t.Errorf("version changed across calls: %d → %d", v, v2)
	}
}

// TestCurrentDataVersion_RootUsesInstanceTracker verifies root-endpoint
// servers (persistent instances) keep their instance-hosted semantics
// where they have a tracker of their own — its value, 0 included, is the
// version — and that a server without one has the endpoint-held version.
func TestCurrentDataVersion_RootUsesInstanceTracker(t *testing.T) {
	t.Parallel()
	noIface := &fakeServerFull{id: 0x0006}
	zero := &dvServer{id: 0x0007, ver: 0}
	seven := &dvServer{id: 0x0008, ver: 7}
	top := &Topology{
		Version: versiontest.Profile(),
		Endpoints: []*Endpoint{
			rootEndpointWith(noIface, zero, seven),
			{Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E},
		},
		VendorID: 0xFFF1, ProductID: 0x8000,
	}
	d := NewTopologyDispatcher(top)
	held := top.Endpoints[0].ClusterDataVersion(0x0006)
	if v, ok := d.CurrentDataVersion(context.Background(), 0, 0x0006); !ok || v != held {
		t.Errorf("no-interface root server: expected the endpoint-held (%d, true), got (%d, %v)", held, v, ok)
	}
	if v, ok := d.CurrentDataVersion(context.Background(), 0, 0x0007); !ok || v != 0 {
		t.Errorf("zero-version root server: expected (0, true), got (%d, %v)", v, ok)
	}
	if v, ok := d.CurrentDataVersion(context.Background(), 0, 0x0008); !ok || v != 7 {
		t.Errorf("root server: expected (7, true), got (%d, %v)", v, ok)
	}
}

// =============================================================================
// renderSourceKey
// =============================================================================

// TestRenderSourceKey_Nil verifies nil input returns empty.
func TestRenderSourceKey_Nil(t *testing.T) {
	t.Parallel()
	if got := renderSourceKey(nil); got != "" {
		t.Errorf("nil → %q, want empty", got)
	}
}

// TestRenderSourceKey_SourceKey pins that the owner's rendering reaches
// the UniqueID hash verbatim. Anything else here — trimming, re-quoting,
// a %v detour — would silently re-fingerprint every already-paired
// endpoint.
func TestRenderSourceKey_SourceKey(t *testing.T) {
	t.Parallel()
	const want = "ccu1|ABC001|2|custom|STATE"
	if got := renderSourceKey(StringKey(want)); got != want {
		t.Errorf("renderSourceKey = %q, want %q", got, want)
	}
}

// TestRenderSourceKey_EndpointKeyPointer verifies pointer SourceKey formatting.
func TestRenderSourceKey_EndpointKeyPointer(t *testing.T) {
	t.Parallel()
	k := StringKey("ccu1|DEV|1|calculated|TEMP")
	got := renderSourceKey(&k)
	if got != k.String() {
		t.Errorf("renderSourceKey(*SourceKey) = %q, want %q", got, k)
	}
}

// TestRenderSourceKey_NilPointer verifies that a nil SourceKey renders empty.
func TestRenderSourceKey_NilPointer(t *testing.T) {
	t.Parallel()
	var k SourceKey
	if got := renderSourceKey(k); got != "" {
		t.Errorf("nil pointer → %q, want empty", got)
	}
}

// stringerKey implements fmt.Stringer.
type stringerKey struct{ s string }

func (k stringerKey) String() string { return k.s }

// TestRenderSourceKey_Stringer verifies the Stringer fallback.
func TestRenderSourceKey_Stringer(t *testing.T) {
	t.Parallel()
	got := renderSourceKey(stringerKey{s: "key-string"})
	if got != "key-string" {
		t.Errorf("got %q, want %q", got, "key-string")
	}
}

// =============================================================================
// deviceTypeRevision
// =============================================================================

// TestDeviceTypeRevision_KnownType verifies that a type in the schema gets
// the schema-driven revision (not 1).
func TestDeviceTypeRevision_KnownType(t *testing.T) {
	t.Parallel()
	// OnOffLight = 0x0100 — always present in the generated schema.
	id := uint16(0x0100)
	got := deviceTypeRevision(versiontest.Profile(), datatype.DeviceTypeID(id))
	want, ok := versiontest.Profile().DeviceTypeRevision(datatype.DeviceTypeID(id))
	if !ok {
		t.Fatal("OnOffLight 0x0100 is not in the generated schema (versiontest.Profile().DeviceTypeRevision): a regeneration dropped it")
	}
	if got != want {
		t.Errorf("deviceTypeRevision(0x0100) = %d, want %d", got, want)
	}
}

// TestDeviceTypeRevision_UnknownType verifies that an unknown device type
// falls back to revision 1.
func TestDeviceTypeRevision_UnknownType(t *testing.T) {
	t.Parallel()
	got := deviceTypeRevision(versiontest.Profile(), 0xFFFF)
	if got != 1 {
		t.Errorf("deviceTypeRevision(0xFFFF) = %d, want 1", got)
	}
}

// =============================================================================
// assignOrReuseID — device-type-drift branch
// =============================================================================

// TestAssignOrReuseID_DeviceTypeDrift verifies that when an endpoint already
// exists but with a different DeviceType, the type is refreshed.
func TestAssignOrReuseID_DeviceTypeDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newInternalFakeStore()

	const key = StringKey("c1|DEV|1|custom|STATE")
	// Pre-seed with device type 0x0100.
	_, _ = fs.UpsertEndpointAssigning(ctx, Record{Key: key, Scope: "c1", DeviceType: 0x0100})

	a := &Assembler{
		store: fs,
		cfg: Config{
			Version:   versiontest.Profile(),
			VendorID:  0x1234,
			ProductID: 0x5678,
		},
	}
	// Call with a new device type — should refresh without error.
	id, err := a.assignOrReuseID(ctx, "c1", key, 0x0101)
	if err != nil {
		t.Fatalf("assignOrReuseID drift: %v", err)
	}
	if id == 0 {
		t.Error("expected non-zero endpoint ID after drift refresh")
	}
	// Verify the stored type was updated.
	rec, err := fs.GetEndpoint(ctx, key)
	if err != nil {
		t.Fatalf("GetEndpoint after drift: %v", err)
	}
	if rec.DeviceType != 0x0101 {
		t.Errorf("DeviceType = 0x%04X, want 0x0101 after refresh", rec.DeviceType)
	}
}

// =============================================================================
// internalFakeStore (white-box Store fake for package endpoint tests)
// =============================================================================

// internalFakeStore is an in-memory Store implementation for white-box tests
// that need direct access to Assembler internals.
type internalFakeStore struct {
	rows   map[SourceKey]Record
	nextID uint16
}

func newInternalFakeStore() *internalFakeStore {
	return &internalFakeStore{
		rows:   make(map[SourceKey]Record),
		nextID: 2,
	}
}

func (s *internalFakeStore) GetEndpoint(_ context.Context, key SourceKey) (Record, error) {
	rec, ok := s.rows[key]
	if !ok {
		return Record{}, ErrNotFound
	}
	return rec, nil
}

func (s *internalFakeStore) UpsertEndpointAssigning(_ context.Context, rec Record) (datatype.EndpointNumber, error) {
	if rec.EndpointID == 0 {
		rec.EndpointID = datatype.EndpointNumber(s.nextID)
		s.nextID++
	}
	s.rows[rec.Key] = rec
	return rec.EndpointID, nil
}

func (s *internalFakeStore) ListEndpoints(_ context.Context, scope string) ([]Record, error) {
	var out []Record
	for _, rec := range s.rows {
		if scope == "" || rec.Scope == scope {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (s *internalFakeStore) RemoveEndpoint(_ context.Context, key SourceKey) error {
	delete(s.rows, key)
	return nil
}

func (s *internalFakeStore) EraseEndpoints(context.Context) error {
	clear(s.rows)
	s.nextID = 2
	return nil
}

var _ Store = (*internalFakeStore)(nil)

// TestInvokeUnsupportedCommandMapsTo0x81 pins that a cluster server
// rejecting a command it does not implement reaches the wire as
// UnsupportedCommand (0x81), not FAILURE (0x01).
func TestInvokeUnsupportedCommandMapsTo0x81(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"typed sentinel":     im.ErrUnsupportedCommand,
		"typed with message": im.UnsupportedCommandf("matter: Identify command 0x%02X not supported", 0x01),
		"typed status error": spec.Errorf(contract.StatusUnsupportedCommand, "measurement: cluster has no commands"),
	} {
		srv := &fakeServerFull{id: 0x0003, invokeErr: err}
		d := NewTopologyDispatcher(makeTopology(makeEndpointFull(2, srv)))
		r := d.Invoke(context.Background(), contract.InternalSubject(), concreteCmdPath(2, 0x0003, 0x01), nil)
		if r.Status != contract.StatusUnsupportedCommand {
			t.Errorf("%s: status = %v, want StatusUnsupportedCommand (0x81)", name, r.Status)
		}
	}
}

// unsortedCommands is a host's own server that lists its commands out of
// id order.
type unsortedCommands struct{ dtServer }

// MatterDescribe implements [contract.ClusterServer].
func (u unsortedCommands) MatterDescribe() contract.ClusterDescription {
	d := u.dtServer.MatterDescribe()
	d.GeneratedCommands = []datatype.CommandID{0x0B, 0x01, 0x05}
	return d
}

// TestCommandListsReadAscending: AcceptedCommandList and
// GeneratedCommandList read in ascending id order whatever order the
// server lists them in, and the server's own slice is left as it is.
// Mirrors matter.js
// packages/node/src/behavior/internal/ServerBehaviorBacking.ts:139-140 at
// 2fc8945be (acceptedIds.sort, [...generatedIds].sort, ascending).
func TestCommandListsReadAscending(t *testing.T) {
	t.Parallel()
	own := []datatype.CommandID{0x40, 0x00, 0x02}
	srv := unsortedCommands{dtServer{id: 0x0008, cmds: own}}
	for attr, want := range map[datatype.AttributeID][]datatype.CommandID{
		spec.AttrAcceptedCommandList:  {0x00, 0x02, 0x40},
		spec.AttrGeneratedCommandList: {0x01, 0x05, 0x0B},
	} {
		// The synthesized list is typed, one form per attribute.
		got, ok := synthesizeGlobalRead(srv.MatterDescribe(), attr)
		typed, isTyped := got.([]datatype.CommandID)
		if !ok || !isTyped || !slices.Equal(typed, want) {
			t.Errorf("0x%04X reads %T %v, want []datatype.CommandID %v", attr, got, got, want)
		}
		if got := GlobalList(versiontest.Profile(), srv, attr); !slices.Equal(got, plainIDs(want)) {
			t.Errorf("GlobalList 0x%04X = %v, want %v", attr, got, want)
		}
	}
	if !slices.Equal(own, []datatype.CommandID{0x40, 0x00, 0x02}) {
		t.Errorf("the server's own list was reordered: %v", own)
	}
}
