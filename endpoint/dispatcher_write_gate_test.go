// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package endpoint

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// recordingServer records every attribute ID passed to MatterWrite so a
// test can prove a read-only write is (or is not) dispatched to the cluster
// server. It advertises a configurable attribute list so wildcard-attribute
// expansion reaches both a read-only and a writable attribute.
type recordingServer struct {
	id         uint32
	attrs      []datatype.AttributeID
	writeCalls []datatype.AttributeID
}

func (s *recordingServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

// MatterDescribe implements [contract.ClusterServer].
func (s *recordingServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         datatype.ClusterID(s.id),
		Attributes: s.attrs,
		Reportable: s.attrs,
	}
}

func (s *recordingServer) MatterWrite(_ context.Context, attr datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	s.writeCalls = append(s.writeCalls, attr)
	return []datatype.AttributeID{attr}, nil
}

func (s *recordingServer) MatterInvoke(_ context.Context, _ datatype.CommandID, _ any) (any, error) {
	return nil, nil
}

var _ contract.ClusterServer = (*recordingServer)(nil)

// recordingSource is a contract.EndpointSource backed by one recordingServer.
type recordingSource struct{ srv *recordingServer }

func (s recordingSource) MatterDeviceType() datatype.DeviceTypeID { return 0x010A }
func (s recordingSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{s.srv}
}

var _ contract.EndpointSource = recordingSource{}

func recordedWrite(calls []datatype.AttributeID, attr datatype.AttributeID) bool {
	return slices.Contains(calls, attr)
}

// TestWrite_ConcreteReadOnlyAttributeRejected verifies a concrete
// WriteRequest to a schema-read-only attribute (OnOff.OnOff 0x0000, access
// "R V") returns UNSUPPORTED_WRITE and never reaches the cluster server.
// Mirrors matter.js AttributeWriteResponse.ts:238-241 at 2fc8945be
// (`if (!limits.writable)`).
func TestWrite_ConcreteReadOnlyAttributeRejected(t *testing.T) {
	t.Parallel()
	srv := &recordingServer{id: 0x0006, attrs: []datatype.AttributeID{0x0000}} // OnOff
	ep := &Endpoint{Version: versiontest.Profile(), ID: 2, Source: recordingSource{srv: srv}}
	d := NewTopologyDispatcher(makeTopology(ep))

	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x0000), im.AttributeValue{Value: true})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusUnsupportedWrite {
		t.Errorf("status = %v, want StatusUnsupportedWrite", results[0].Status)
	}
	if len(srv.writeCalls) != 0 {
		t.Errorf("read-only write reached the cluster server (calls=%v); it must be rejected before dispatch", srv.writeCalls)
	}
}

// TestWrite_ConcreteWritableAttributeProceeds verifies a concrete write to a
// schema-writable attribute (OnOff.OnTime 0x4001, access "RW VO") is
// dispatched to the cluster server and reported successful.
func TestWrite_ConcreteWritableAttributeProceeds(t *testing.T) {
	t.Parallel()
	srv := &recordingServer{id: 0x0006, attrs: []datatype.AttributeID{0x4001}}
	ep := &Endpoint{Version: versiontest.Profile(), ID: 2, Source: recordingSource{srv: srv}}
	d := NewTopologyDispatcher(makeTopology(ep))

	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x4001), im.AttributeValue{Value: uint16(5)})
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Status != contract.StatusSuccess {
		t.Errorf("status = %v, want StatusSuccess", results[0].Status)
	}
	if len(srv.writeCalls) != 1 || srv.writeCalls[0] != 0x4001 {
		t.Errorf("writable write did not reach the cluster server exactly once; calls=%v", srv.writeCalls)
	}
}

// TestWrite_WildcardSkipsReadOnlyAttribute verifies a wildcard-attribute
// write silently skips the read-only attribute (no result entry, no
// dispatch) while still writing the writable one. Mirrors matter.js
// AttributeWriteResponse.ts:338-340 (`if (!attribute.limits.writable)
// return;`).
func TestWrite_WildcardSkipsReadOnlyAttribute(t *testing.T) {
	t.Parallel()
	// OnOff cluster exposing a read-only (0x0000) and a writable (0x4001) attr.
	srv := &recordingServer{id: 0x0006, attrs: []datatype.AttributeID{0x0000, 0x4001}}
	ep := &Endpoint{Version: versiontest.Profile(), ID: 2, Source: recordingSource{srv: srv}}
	d := NewTopologyDispatcher(makeTopology(ep))

	path := im.ConcreteAttributePath{
		Endpoint:     2,
		Cluster:      0x0006,
		HasEndpoint:  true,
		HasCluster:   true,
		HasAttribute: false, // wildcard attribute
	}
	results := d.Write(context.Background(), contract.InternalSubject(), path, im.AttributeValue{Value: uint16(1)})

	// The read-only attr is skipped silently: no result entry for it.
	for _, r := range results {
		if r.Path.Attribute == 0x0000 {
			t.Errorf("wildcard write produced a result for read-only attr 0x0000 (status %v); it must be skipped silently", r.Status)
		}
	}
	// And it never reaches the cluster server.
	if recordedWrite(srv.writeCalls, 0x0000) {
		t.Errorf("wildcard write dispatched read-only attr 0x0000 to the cluster server; calls=%v", srv.writeCalls)
	}
	// The writable attr is still written.
	if !recordedWrite(srv.writeCalls, 0x4001) {
		t.Errorf("wildcard write did not dispatch writable attr 0x4001; calls=%v", srv.writeCalls)
	}
}

// TestWrite_WildcardEndpointSkipsReadOnlyAttributeSilently verifies that a
// path is only "concrete" when it names the endpoint too: a wildcard-endpoint
// write to a concrete read-only attribute must skip every match silently
// instead of reporting one UNSUPPORTED_WRITE per endpoint hosting the
// cluster. Those statuses enumerate the bridge's topology to a peer whose
// authorization has not even been evaluated yet — the read-only verdict runs
// before the access-control gate. matter.js routes exactly this shape
// (endpointId undefined, clusterId + attributeId set) into
// #writeAttributeForWildcard, which returns silently
// (AttributeWriteResponse.ts:338-340, `if (!attribute.limits.writable)`).
func TestWrite_WildcardEndpointSkipsReadOnlyAttributeSilently(t *testing.T) {
	t.Parallel()
	// Two endpoints hosting OnOff — the wildcard resolves to both.
	srvA := &recordingServer{id: 0x0006, attrs: []datatype.AttributeID{0x0000, 0x4001}}
	srvB := &recordingServer{id: 0x0006, attrs: []datatype.AttributeID{0x0000, 0x4001}}
	epA := &Endpoint{Version: versiontest.Profile(), ID: 3, Source: recordingSource{srv: srvA}}
	epB := &Endpoint{Version: versiontest.Profile(), ID: 4, Source: recordingSource{srv: srvB}}
	d := NewTopologyDispatcher(makeTopology(epA, epB))

	path := im.ConcreteAttributePath{
		Cluster:      0x0006,
		Attribute:    0x0000, // OnOff.OnOff — access "R V"
		HasEndpoint:  false,  // wildcard endpoint
		HasCluster:   true,
		HasAttribute: true,
	}
	results := d.Write(context.Background(), contract.InternalSubject(), path, im.AttributeValue{Value: true})

	if len(results) != 0 {
		t.Errorf("wildcard-endpoint write to a read-only attribute produced %d status(es) %+v; matter.js skips silently", len(results), results)
	}
	if len(srvA.writeCalls) != 0 || len(srvB.writeCalls) != 0 {
		t.Errorf("read-only write reached a cluster server; calls=%v %v", srvA.writeCalls, srvB.writeCalls)
	}
}

// TestWrite_UnlistedAttributeIsUnsupportedAttribute verifies a concrete write
// to an attribute the cluster does not list answers UNSUPPORTED_ATTRIBUTE
// and never reaches the server — before, and regardless of, its schema
// writability (matter.js AttributeWriteResponse.ts:234-236,
// `Status.UnsupportedAttribute`). OnTime is schema-writable; this server
// simply does not implement it. connectedhomeip's TC-IDM-3.2 step 3 makes
// such a write ("write an unsupported attribute", TC_IDM_3_2.py:89).
func TestWrite_UnlistedAttributeIsUnsupportedAttribute(t *testing.T) {
	t.Parallel()
	srv := &recordingServer{id: 0x0006, attrs: []datatype.AttributeID{0x0000}}
	ep := &Endpoint{Version: versiontest.Profile(), ID: 2, Source: recordingSource{srv: srv}}
	d := NewTopologyDispatcher(makeTopology(ep))
	results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(2, 0x0006, 0x4001), im.AttributeValue{Value: uint16(5)})
	if len(results) != 1 || results[0].Status != contract.StatusUnsupportedAttribute {
		t.Fatalf("results = %+v, want one UNSUPPORTED_ATTRIBUTE", results)
	}
	if len(srv.writeCalls) != 0 {
		t.Errorf("the write reached the server: %v", srv.writeCalls)
	}
}

// TestWrite_GlobalAttributesAreNeverWritable pins that a concrete write to
// any global attribute answers UNSUPPORTED_WRITE without reaching the cluster
// server, which does not list them. connectedhomeip's TC-ACE-2.2 writes the
// attributes an AttributeList names and accepts only UNSUPPORTED_WRITE or
// UNSUPPORTED_ACCESS for one that is not writable (`Status.UnsupportedWrite,
// Status.UnsupportedAccess`, TC_AccessChecker.py:458-462); matter.js models
// them read-only (AttributeWriteResponse.ts:238-241 at 2fc8945be,
// `if (!limits.writable)`).
func TestWrite_GlobalAttributesAreNeverWritable(t *testing.T) {
	t.Parallel()
	srv := &recordingServer{id: 0x0081, attrs: []datatype.AttributeID{0x0000}}
	ep := &Endpoint{Version: versiontest.Profile(), ID: 4, Source: recordingSource{srv: srv}}
	d := NewTopologyDispatcher(makeTopology(ep))
	for _, attr := range []uint32{0xFFF8, 0xFFF9, 0xFFFA, 0xFFFB, 0xFFFC, 0xFFFD} {
		results := d.Write(context.Background(), contract.InternalSubject(), concreteAttrPath(4, 0x0081, datatype.AttributeID(attr)), im.AttributeValue{Value: uint16(1)})
		if len(results) != 1 || results[0].Status != contract.StatusUnsupportedWrite {
			t.Errorf("write 0x%04X: %+v, want one UNSUPPORTED_WRITE", attr, results)
		}
	}
	if len(srv.writeCalls) != 0 {
		t.Errorf("a global-attribute write reached the cluster server: %v", srv.writeCalls)
	}
}

// listServer keeps one writable list attribute (Binding-like, 0x0000 on a
// cluster outside the read-only table) and records what is written.
type listServer struct {
	list    []uint16
	written [][]uint16
}

func (s *listServer) MatterRead(ctx context.Context, attr datatype.AttributeID) (any, bool) {
	if attr == 0 {
		return append([]uint16(nil), s.list...), true
	}
	return nil, false
}

// MatterDescribe implements [contract.ClusterServer].
func (s *listServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         0xFFF1FC01,
		Attributes: []datatype.AttributeID{0},
		Reportable: []datatype.AttributeID{0},
	}
}

func (s *listServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, v any) ([]datatype.AttributeID, error) {
	l, _ := v.([]uint16)
	s.list = l
	s.written = append(s.written, l)
	return []datatype.AttributeID{attrID}, nil
}

func (s *listServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

type listSource struct{ srv *listServer }

func (s listSource) MatterDeviceType() datatype.DeviceTypeID { return 0x010A }
func (s listSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{s.srv}
}

// TestWrite_ListAppendAppendsToTheCurrentList pins the list-append write
// (null ListIndex, Matter §10.6.4.3.1): the element is appended to the list
// as it stands, as matter.js AttributeWriteResponse applies it. A controller
// writes a long list as a replace followed by appends (chip
// TestOnlyWriteAttributeWithLegacyList, TC-ACL-2.3/2.5). A value that is not
// one element of the list's type is a CONSTRAINT_ERROR.
func TestWrite_ListAppendAppendsToTheCurrentList(t *testing.T) {
	t.Parallel()
	srv := &listServer{list: []uint16{1}}
	ep := &Endpoint{Version: versiontest.Profile(), ID: 3, Source: listSource{srv: srv}}
	d := NewTopologyDispatcher(makeTopology(ep))
	path := concreteAttrPath(3, srv.MatterDescribe().ID, 0)
	path.HasListIndex, path.ListAppend = true, true

	res := d.Write(context.Background(), contract.InternalSubject(), path, im.AttributeValue{Value: []uint16{7}})
	if len(res) != 1 || res[0].Status != contract.StatusSuccess {
		t.Fatalf("append: %+v", res)
	}
	if !slices.Equal(srv.list, []uint16{1, 7}) {
		t.Fatalf("list after append = %v, want [1 7]", srv.list)
	}
	res = d.Write(context.Background(), contract.InternalSubject(), path, im.AttributeValue{Value: []string{"x"}})
	if len(res) != 1 || res[0].Status != contract.StatusConstraintError {
		t.Fatalf("append of a mistyped element: %+v, want CONSTRAINT_ERROR", res)
	}
}

// TestWrite_GroupListAppendOnEveryMemberEndpoint pins a group write's list
// ADD over several member endpoints: every endpoint appends the request's
// own element to its own list, as connectedhomeip hands every mapped
// endpoint a fresh reader over the request's value
// (src/app/WriteHandler.cpp:557 `chip::TLV::TLVReader tmpDataReader(dataReader);`,
// WriteHandler.cpp:561 WriteClusterData at 043d5633). A list chunked into a REPLACE and
// ADDs ends equal on every member.
func TestWrite_GroupListAppendOnEveryMemberEndpoint(t *testing.T) {
	t.Parallel()
	const cl, listAttr = uint32(0xFFF1FC01), uint32(0x0005)
	a := &gateServer{id: cl, attrs: []datatype.AttributeID{datatype.AttributeID(listAttr)}, vals: map[datatype.AttributeID]any{datatype.AttributeID(listAttr): []uint16{1, 2}}}
	b := &gateServer{id: cl, attrs: []datatype.AttributeID{datatype.AttributeID(listAttr)}, vals: map[datatype.AttributeID]any{datatype.AttributeID(listAttr): []uint16{1, 2}}}
	d := NewTopologyDispatcher(makeTopology(
		&Endpoint{Version: versiontest.Profile(), ID: 2, Source: gateSource{srvs: []contract.ClusterServer{a}}},
		&Endpoint{Version: versiontest.Profile(), ID: 3, Source: gateSource{srvs: []contract.ClusterServer{b}}},
	))
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{groupEntry(1, datatype.PrivilegeManage, nil, nil)}})
	gctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 1, Group: contract.GroupSubject{GroupID: 0x0101, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{2, 3}}, FabricFiltered: true})
	replace := im.ConcreteAttributePath{Cluster: datatype.ClusterID(cl), Attribute: datatype.AttributeID(listAttr), HasCluster: true, HasAttribute: true}
	add := replace
	add.HasListIndex, add.ListAppend = true, true
	st := im.HandleGroupWrite(gctx, d, contract.SubjectOf(gctx), im.WriteRequest{SuppressResponse: true, Writes: []im.AttributeWrite{
		{Path: replace, Value: im.AttributeValue{Value: []uint16{}}},
		{Path: add, Value: im.AttributeValue{Value: []uint16{7}}},
		{Path: add, Value: im.AttributeValue{Value: []uint16{8}}},
		{Path: add, Value: im.AttributeValue{Value: []uint16{9}}},
	}}).Status
	if st != contract.StatusSuccess {
		t.Fatalf("group write: status %v, want Success", st)
	}
	for _, m := range []struct {
		ep  datatype.EndpointNumber
		srv *gateServer
	}{{2, a}, {3, b}} {
		if got := m.srv.vals[datatype.AttributeID(listAttr)]; !slices.Equal(got.([]uint16), []uint16{7, 8, 9}) || m.srv.writes != 4 {
			t.Errorf("endpoint %d: list %v after %d writes, want [7 8 9] after 4", m.ep, got, m.srv.writes)
		}
	}
}
