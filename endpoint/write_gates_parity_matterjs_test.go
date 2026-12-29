// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

// The per-path rules of a write through im.HandleWrite and the
// TopologyDispatcher, after matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts at 2fc8945be.

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

const (
	gateOnOff  = uint32(0x0006)
	gateOnTime = uint32(0x4001) // writable uint16
)

func onTimeServer() *gateServer {
	return &gateServer{id: gateOnOff, attrs: []datatype.AttributeID{0x0000, datatype.AttributeID(gateOnTime)}, vals: map[datatype.AttributeID]any{datatype.AttributeID(gateOnTime): uint16(0), 0x0000: false}}
}

func writeOf(p im.ConcreteAttributePath, v any) im.AttributeWrite {
	return im.AttributeWrite{Path: p, Value: im.AttributeValue{Value: v}}
}

// TestWriteNumericListIndexParity: a write path with a numeric ListIndex
// ends the interaction with INVALID_ACTION where the value would be
// written — an absent or a read-only attribute answers its status first —
// with the elements before it written and nothing written for it
// (AttributeWriteResponse.ts:426-431 at 2fc8945be, thrown outside the try of
// writeValue).
func TestWriteNumericListIndexParity(t *testing.T) {
	t.Parallel()
	indexed := func(p im.ConcreteAttributePath) im.ConcreteAttributePath {
		p.HasListIndex, p.ListIndex = true, 3
		return p
	}
	wildcard := im.ConcreteAttributePath{Cluster: datatype.ClusterID(gateOnOff), Attribute: datatype.AttributeID(gateOnTime), HasCluster: true, HasAttribute: true}
	for _, c := range []struct {
		name       string
		writes     []im.AttributeWrite
		wantStatus contract.Status
		wantResp   []contract.Status
		wantWrites int
	}{
		{"concrete", []im.AttributeWrite{writeOf(indexed(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime))), uint16(7))}, contract.StatusInvalidAction, nil, 0},
		{"after a written element", []im.AttributeWrite{
			writeOf(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime)), uint16(5)),
			writeOf(indexed(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime))), uint16(7)),
			writeOf(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime)), uint16(9)),
		}, contract.StatusInvalidAction, []contract.Status{contract.StatusSuccess}, 1},
		{"attribute absent: its status first", []im.AttributeWrite{writeOf(indexed(concreteAttrPath(2, datatype.ClusterID(gateOnOff), 0x4002)), uint16(7))}, contract.StatusSuccess, []contract.Status{contract.StatusUnsupportedAttribute}, 0},
		{"read-only attribute: its status first", []im.AttributeWrite{writeOf(indexed(concreteAttrPath(2, datatype.ClusterID(gateOnOff), 0x0000)), true)}, contract.StatusSuccess, []contract.Status{contract.StatusUnsupportedWrite}, 0},
		{"wildcard endpoint", []im.AttributeWrite{writeOf(indexed(wildcard), uint16(7))}, contract.StatusInvalidAction, nil, 0},
	} {
		srv := onTimeServer()
		d := gateDispatcher(t, datatype.PrivilegeAdminister, srv)
		resp := im.HandleWrite(caseCtx(false), d, contract.SubjectOf(caseCtx(false)), im.WriteRequest{Writes: c.writes}).Response
		if resp.Status != c.wantStatus {
			t.Errorf("%s: interaction status %v, want %v", c.name, resp.Status, c.wantStatus)
		}
		if len(resp.Responses) != len(c.wantResp) {
			t.Errorf("%s: responses %+v, want %v", c.name, resp.Responses, c.wantResp)
		} else {
			for i, r := range resp.Responses {
				if r.Status.Status != c.wantResp[i] {
					t.Errorf("%s: response %d status %v, want %v", c.name, i, r.Status.Status, c.wantResp[i])
				}
			}
		}
		if srv.writes != c.wantWrites {
			t.Errorf("%s: %d writes, want %d", c.name, srv.writes, c.wantWrites)
		}
	}

	// The timed check comes before it: an attribute with the timed quality
	// outside a timed interaction answers NEEDS_TIMED_INTERACTION on a
	// concrete path and is skipped on a wildcard one, the interaction going
	// on (AttributeWriteResponse.ts:250-254 and :350-352 before writeValue's
	// :426-431 at 2fc8945be); inside a timed interaction the index ends it.
	for _, c := range []struct {
		name       string
		ctx        context.Context
		writes     []im.AttributeWrite
		wantStatus contract.Status
		wantResp   []contract.Status
	}{
		{"timed attribute, untimed, concrete", caseCtx(false), []im.AttributeWrite{
			writeOf(indexed(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime))), uint16(7)),
			writeOf(concreteAttrPath(2, datatype.ClusterID(gateOnOff), 0x0000), true),
		}, contract.StatusSuccess, []contract.Status{contract.StatusNeedsTimedInteraction, contract.StatusUnsupportedWrite}},
		{"timed attribute, untimed, wildcard endpoint", caseCtx(false), []im.AttributeWrite{writeOf(indexed(wildcard), uint16(7))}, contract.StatusSuccess, nil},
		{"timed attribute, timed, concrete", caseCtx(true), []im.AttributeWrite{writeOf(indexed(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime))), uint16(7))}, contract.StatusInvalidAction, nil},
		{"timed attribute, timed, wildcard endpoint", caseCtx(true), []im.AttributeWrite{writeOf(indexed(wildcard), uint16(7))}, contract.StatusInvalidAction, nil},
	} {
		srv := onTimeServer()
		d := gateDispatcher(t, datatype.PrivilegeAdminister, srv)
		d.timedWrite = &timedWriteTable{isTimed: func(c datatype.ClusterID, a datatype.AttributeID) bool {
			return c == datatype.ClusterID(gateOnOff) && a == datatype.AttributeID(gateOnTime)
		}}
		resp := im.HandleWrite(c.ctx, d, contract.SubjectOf(c.ctx), im.WriteRequest{Writes: c.writes}).Response
		got := make([]contract.Status, len(resp.Responses))
		for i, r := range resp.Responses {
			got[i] = r.Status.Status
		}
		if resp.Status != c.wantStatus || !slices.Equal(got, c.wantResp) || srv.writes != 0 {
			t.Errorf("%s: interaction %v, responses %v after %d writes, want %v, %v after none", c.name, resp.Status, got, srv.writes, c.wantStatus, c.wantResp)
		}
	}

	// A group write takes the wildcard path: the element ends the group
	// interaction, nothing written for it.
	srv := onTimeServer()
	d := NewTopologyDispatcher(makeTopology(&Endpoint{Version: versiontest.Profile(), ID: 2, Source: gateSource{srvs: []contract.ClusterServer{srv}}}))
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{groupEntry(1, datatype.PrivilegeManage, nil, nil)}})
	gctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 1, Group: contract.GroupSubject{GroupID: 0x0101, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{2}}, FabricFiltered: true})
	if st := im.HandleGroupWrite(gctx, d, contract.SubjectOf(gctx), im.WriteRequest{SuppressResponse: true, Writes: []im.AttributeWrite{writeOf(indexed(wildcard), uint16(7))}}).Status; st != contract.StatusInvalidAction || srv.writes != 0 {
		t.Errorf("group: status %v after %d writes, want INVALID_ACTION after none", st, srv.writes)
	}
}

// TestWriteOtherNodeParity: a write path naming a node other than this one
// is not written. A concrete path answers UNSUPPORTED_NODE before any other
// check (AttributeWriteResponse.ts:178-180 at 2fc8945be); a wildcard or group
// path is dropped without a status (:128-130). The node is this node's id
// on the session's fabric (packages/protocol/src/action/server/DataResponse.ts:54-63).
func TestWriteOtherNodeParity(t *testing.T) {
	t.Parallel()
	const local, other = uint64(0x2222), uint64(0xDEADBEEF)
	onNode := func(p im.ConcreteAttributePath, node datatype.NodeID) im.ConcreteAttributePath {
		p.Node, p.HasNode = node, true
		return p
	}
	wildcard := im.ConcreteAttributePath{Cluster: datatype.ClusterID(gateOnOff), Attribute: datatype.AttributeID(gateOnTime), HasCluster: true, HasAttribute: true}
	stamped := contract.WithSubject(caseCtx(false), func() contract.Subject {
		s := contract.SubjectOf(caseCtx(false))
		s.LocalNodeID = datatype.NodeID(local)
		return s
	}())
	for _, c := range []struct {
		name       string
		ctx        context.Context
		path       im.ConcreteAttributePath
		want       []contract.Status
		wantWrites int
	}{
		{"concrete, another node", stamped, onNode(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime)), datatype.NodeID(other)), []contract.Status{contract.StatusUnsupportedNode}, 0},
		{"concrete, another node, endpoint absent: the node first", stamped, onNode(concreteAttrPath(42, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime)), datatype.NodeID(other)), []contract.Status{contract.StatusUnsupportedNode}, 0},
		{"wildcard endpoint, another node", stamped, onNode(wildcard, datatype.NodeID(other)), nil, 0},
		{"concrete, this node", stamped, onNode(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime)), datatype.NodeID(local)), []contract.Status{contract.StatusSuccess}, 1},
		{"concrete, local node id 0: compared as any other", caseCtx(false), onNode(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime)), datatype.NodeID(other)), []contract.Status{contract.StatusUnsupportedNode}, 0},
	} {
		srv := onTimeServer()
		d := gateDispatcher(t, datatype.PrivilegeAdminister, srv)
		resp := im.HandleWrite(c.ctx, d, contract.SubjectOf(c.ctx), im.WriteRequest{Writes: []im.AttributeWrite{writeOf(c.path, uint16(7))}}).Response
		if len(resp.Responses) != len(c.want) {
			t.Errorf("%s: responses %+v, want %v", c.name, resp.Responses, c.want)
		} else {
			for i, r := range resp.Responses {
				if r.Status.Status != c.want[i] {
					t.Errorf("%s: response %d status %v, want %v", c.name, i, r.Status.Status, c.want[i])
				}
			}
		}
		if srv.writes != c.wantWrites {
			t.Errorf("%s: %d writes, want %d", c.name, srv.writes, c.wantWrites)
		}
	}

	// A group write takes the wildcard path: dropped without a status.
	srv := onTimeServer()
	d := NewTopologyDispatcher(makeTopology(&Endpoint{Version: versiontest.Profile(), ID: 2, Source: gateSource{srvs: []contract.ClusterServer{srv}}}))
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{groupEntry(1, datatype.PrivilegeManage, nil, nil)}})
	gctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 1, Group: contract.GroupSubject{GroupID: 0x0101, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{2}}, LocalNodeID: datatype.NodeID(local), FabricFiltered: true})
	if st := im.HandleGroupWrite(gctx, d, contract.SubjectOf(gctx), im.WriteRequest{SuppressResponse: true, Writes: []im.AttributeWrite{writeOf(onNode(wildcard, datatype.NodeID(other)), uint16(7))}}).Status; st != contract.StatusSuccess || srv.writes != 0 {
		t.Errorf("group, another node: status %v after %d writes, want Success after none", st, srv.writes)
	}
}

// TestWriteAppendToNonListParity: an ADD (null ListIndex) to an attribute
// that is not a list answers INVALID_ACTION for its path
// (AttributeWriteResponse.ts:446-453 at 2fc8945be, thrown inside the try of
// writeValue, :463-469); an element of the wrong type for a list stays
// CONSTRAINT_ERROR.
func TestWriteAppendToNonListParity(t *testing.T) {
	t.Parallel()
	add := func(p im.ConcreteAttributePath) im.ConcreteAttributePath {
		p.HasListIndex, p.ListAppend = true, true
		return p
	}
	const listAttr = uint32(0x4005)
	srv := &gateServer{id: gateOnOff, attrs: []datatype.AttributeID{datatype.AttributeID(gateOnTime), datatype.AttributeID(listAttr)}, vals: map[datatype.AttributeID]any{datatype.AttributeID(gateOnTime): uint16(0), datatype.AttributeID(listAttr): []uint16{1}}}
	d := gateDispatcher(t, datatype.PrivilegeAdminister, srv)
	resp := im.HandleWrite(caseCtx(false), d, contract.SubjectOf(caseCtx(false)), im.WriteRequest{Writes: []im.AttributeWrite{
		writeOf(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime)), uint16(7)),
		writeOf(add(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(gateOnTime))), []uint16{9}),
		writeOf(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(listAttr)), []uint16{1}),
		writeOf(add(concreteAttrPath(2, datatype.ClusterID(gateOnOff), datatype.AttributeID(listAttr))), []string{"x"}),
	}}).Response
	want := []contract.Status{contract.StatusSuccess, contract.StatusInvalidAction, contract.StatusSuccess, contract.StatusConstraintError}
	if len(resp.Responses) != len(want) {
		t.Fatalf("responses %+v, want %v", resp.Responses, want)
	}
	for i, r := range resp.Responses {
		if r.Status.Status != want[i] {
			t.Errorf("response %d: status %v, want %v", i, r.Status.Status, want[i])
		}
	}
}
