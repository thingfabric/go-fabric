// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

// Behavioural parity for group-addressed interactions against matter.js
// HEAD: packages/node/src/node/server/InteractionServer.ts
// (handleInvokeRequest / handleWriteRequest on a group session) and
// packages/protocol/src/action/server/CommandInvokeResponse.ts /
// AttributeWriteResponse.ts (#processWildcard and the wildcard target
// checks). Each case names the rule it pins.

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// groupFakeDispatcher hosts cluster 6 (commands 0..2) on endpoints 2, 3
// and 4, records what runs where and the privileges asked for, and denies
// access on the endpoints of a table.
type groupFakeDispatcher struct {
	timed bool // every command needs a timed interaction
	testCapabilities

	mu       sync.Mutex
	invoked  []uint16
	written  []uint16
	deny     map[uint16]bool      // endpoint → ACL denies
	acl      []datatype.Privilege // privileges requested
	readOnly bool
	// timedStamp records Timed and IsPeer of the last WriteAuthorized
	// subject.
	timedStamp struct{ timed, known bool }
}

// Version implements [im.Dispatcher].
func (*groupFakeDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *groupFakeDispatcher) Read(context.Context, contract.Subject, ConcreteAttributePath) []ReadResult {
	return nil
}

func (d *groupFakeDispatcher) Write(_ context.Context, subject contract.Subject, p ConcreteAttributePath, _ AttributeValue) []WriteResult {
	return []WriteResult{{Path: p}}
}

func (d *groupFakeDispatcher) Invoke(_ context.Context, subject contract.Subject, p ConcreteCommandPath, _ any) InvokeResult {
	return InvokeResult{Path: p}
}

func (d *groupFakeDispatcher) InvokeAuthorized(_ context.Context, subject contract.Subject, p WildcardCommandPath, _ any, authorize CommandAuthorizer) []InvokeResult {
	var out []InvokeResult
	for _, ep := range []uint16{0, 2, 3, 4} {
		if ep == 0 || p.Cluster != 6 || p.Command > 2 {
			continue
		}
		if !authorize(datatype.EndpointNumber(ep), p.Cluster, p.Command).IsSuccess() {
			continue
		}
		d.mu.Lock()
		d.invoked = append(d.invoked, ep)
		d.mu.Unlock()
		out = append(out, InvokeResult{Path: p.At(datatype.EndpointNumber(ep))})
	}
	return out
}

func (d *groupFakeDispatcher) WriteAuthorized(ctx context.Context, subject contract.Subject, p ConcreteAttributePath, _ AttributeValue, authorize WriteAuthorizer) []WriteResult {
	d.mu.Lock()
	d.timedStamp.timed, d.timedStamp.known = subject.Timed, subject.IsPeer()
	d.mu.Unlock()
	if d.readOnly {
		return nil
	}
	for _, ep := range []uint16{0, 2, 3, 4} {
		if ep == 0 || p.Cluster != 6 {
			continue
		}
		if !authorize(datatype.EndpointNumber(ep), p.Cluster, p.Attribute).IsSuccess() {
			continue
		}
		d.mu.Lock()
		d.written = append(d.written, ep)
		d.mu.Unlock()
	}
	return nil
}

func (d *groupFakeDispatcher) CheckACL(ctx context.Context, subject contract.Subject, endpoint datatype.EndpointNumber, _ datatype.ClusterID, privilege datatype.Privilege) contract.Status {
	fabric, node, cats := subject.Fabric, subject.NodeID, subject.CATs
	d.mu.Lock()
	d.acl = append(d.acl, privilege)
	d.mu.Unlock()
	if _, ok := subject.Group, subject.IsGroup(); !ok || node != 0 || cats != nil || fabric != 7 {
		return contract.StatusUnsupportedAccess
	}
	if d.deny[uint16(endpoint)] {
		return contract.StatusUnsupportedAccess
	}
	return contract.StatusSuccess
}

func (d *groupFakeDispatcher) IsTimedCommand(datatype.EndpointNumber, datatype.ClusterID, datatype.CommandID) bool {
	return d.timed
}

func (d *groupFakeDispatcher) MinInvokePrivilege(_ datatype.EndpointNumber, _ datatype.ClusterID, cmd datatype.CommandID) datatype.Privilege {
	if cmd == 1 {
		return 4
	}
	return 3
}

func (d *groupFakeDispatcher) MinWritePrivilege(datatype.EndpointNumber, datatype.ClusterID, datatype.AttributeID) datatype.Privilege {
	return 4
}

func groupCtx(endpoints ...datatype.EndpointNumber) context.Context {
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 7})
	return contract.WithSubject(ctx, func() contract.Subject {
		s := contract.SubjectOf(ctx)
		s.AuthMode = datatype.AuthModeGroup
		s.Group = contract.GroupSubject{GroupID: 0x0101, HasValidMapping: true, Endpoints: endpoints}
		return s
	}())
}

func wildcardInvoke(cluster datatype.ClusterID, cmd datatype.CommandID) CommandInvocation {
	return CommandInvocation{Path: WildcardCommandPath{Cluster: cluster, Command: cmd}}
}

func TestGroupInvokeParityMatterJS(t *testing.T) {
	t.Parallel()
	toggle := wildcardInvoke(6, 2)
	concrete := toggle
	concrete.Path = WildcardCommandPath{Cluster: 6, Command: 2}.At(2)
	// "#processWildcard: clusterId and commandId are required" is the
	// decoder's: a CommandPathIB without its command never decodes
	// (TestCommandPathDecodesIntoItsType).

	cases := []struct {
		name    string
		req     InvokeRequest
		members []datatype.EndpointNumber
		timed   bool
		deny    map[uint16]bool
		want    contract.Status
		ran     []uint16
	}{
		{"handleInvokeRequest: a TimedRequest flag mismatches the absent timed interaction", InvokeRequest{TimedRequest: true, Invokes: []CommandInvocation{toggle}}, []datatype.EndpointNumber{2}, false, nil, contract.StatusTimedRequestMismatch, nil},
		{"process: group commands cannot be concrete paths", InvokeRequest{Invokes: []CommandInvocation{concrete}}, []datatype.EndpointNumber{2}, false, nil, contract.StatusInvalidAction, nil},
		{"process: a wildcard path must not share the message", InvokeRequest{Invokes: []CommandInvocation{toggle, toggle}}, []datatype.EndpointNumber{2}, false, nil, contract.StatusInvalidAction, nil},
		{"#processWildcard: no member endpoints, nothing runs", InvokeRequest{Invokes: []CommandInvocation{toggle}}, nil, false, nil, contract.StatusSuccess, nil},
		{"#wildcardEndpoints: only member endpoints", InvokeRequest{Invokes: []CommandInvocation{toggle}}, []datatype.EndpointNumber{2, 4}, false, nil, contract.StatusSuccess, []uint16{2, 4}},
		{"#wildcardTargetOf: a denied endpoint is skipped", InvokeRequest{Invokes: []CommandInvocation{toggle}}, []datatype.EndpointNumber{2, 3, 4}, false, map[uint16]bool{3: true}, contract.StatusSuccess, []uint16{2, 4}},
		{"#wildcardTargetOf: a timed-required command is skipped", InvokeRequest{Invokes: []CommandInvocation{toggle}}, []datatype.EndpointNumber{2, 3}, true, nil, contract.StatusSuccess, nil},
		{"#invokeCommand: fields that failed decoding run nowhere", InvokeRequest{Invokes: []CommandInvocation{{Path: toggle.Path, DecodeStatus: contract.StatusConstraintError}}}, []datatype.EndpointNumber{2}, false, nil, contract.StatusConstraintError, nil},
	}
	for _, tc := range cases {
		d := &groupFakeDispatcher{deny: tc.deny, timed: tc.timed}
		if got := HandleGroupInvoke(groupCtx(tc.members...), d, contract.SubjectOf(groupCtx(tc.members...)), tc.req).Status; got != tc.want {
			t.Errorf("%s: status %v, want %v", tc.name, got, tc.want)
		}
		if !slices.Equal(d.invoked, tc.ran) {
			t.Errorf("%s: ran on %v, want %v", tc.name, d.invoked, tc.ran)
		}
	}

	// The command's own privilege is what the Group subject is checked
	// for (#wildcardTargetOf: limits.writeLevel).
	d := &groupFakeDispatcher{}
	HandleGroupInvoke(groupCtx(2), d, contract.SubjectOf(groupCtx(2)), InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(6, 1)}})
	if !slices.Equal(d.acl, []datatype.Privilege{datatype.PrivilegeManage}) {
		t.Errorf("privileges checked = %v, want the command's Manage (4)", d.acl)
	}

	// No Group subject: nothing runs.
	d = &groupFakeDispatcher{}
	HandleGroupInvoke(context.Background(), d, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 7}, InvokeRequest{Invokes: []CommandInvocation{toggle}})
	if len(d.invoked) != 0 {
		t.Error("a group invoke without a Group subject ran")
	}
}

// plainDispatcher grants nothing ([testCapabilities]) and has no
// authorizing paths.
type plainDispatcher struct {
	testCapabilities
}

// Version implements [im.Dispatcher].
func (plainDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (plainDispatcher) Read(context.Context, contract.Subject, ConcreteAttributePath) []ReadResult {
	return nil
}

func (plainDispatcher) Write(context.Context, contract.Subject, ConcreteAttributePath, AttributeValue) []WriteResult {
	return nil
}

func (plainDispatcher) Invoke(_ context.Context, subject contract.Subject, p ConcreteCommandPath, _ any) InvokeResult {
	return InvokeResult{Path: p}
}

func TestGroupInteractionsFailClosed(t *testing.T) {
	t.Parallel()
	toggle := InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(6, 2)}}
	// An access check that grants nothing denies every location.
	type noACL struct {
		AuthorizingInvoker
		AuthorizingWriter
		Dispatcher
	}
	inner := &groupFakeDispatcher{}
	d := noACL{AuthorizingInvoker: inner, AuthorizingWriter: inner, Dispatcher: plainDispatcher{}}
	HandleGroupInvoke(groupCtx(2, 3), d, contract.SubjectOf(groupCtx(2, 3)), toggle)
	if len(inner.invoked) != 0 {
		t.Errorf("ran on %v though the access check grants nothing", inner.invoked)
	}
	HandleGroupWrite(groupCtx(2, 3), d, contract.SubjectOf(groupCtx(2, 3)), WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{{Path: ConcreteAttributePath{Cluster: 6, Attribute: 0x4001, HasCluster: true, HasAttribute: true}}}})
	if len(inner.written) != 0 {
		t.Errorf("wrote on %v though the access check grants nothing", inner.written)
	}
	// A Group subject without a fabric is denied as well.
	d2 := &groupFakeDispatcher{}
	HandleGroupInvoke(context.Background(), d2, contract.Subject{AuthMode: datatype.AuthModeGroup, Group: contract.GroupSubject{GroupID: 1, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{2}}}, toggle)
	if len(d2.invoked) != 0 {
		t.Errorf("ran on %v without a fabric", d2.invoked)
	}
}

func TestGroupWriteParityMatterJS(t *testing.T) {
	t.Parallel()
	attr := AttributeWrite{Path: ConcreteAttributePath{Cluster: 6, Attribute: 0x4001, HasCluster: true, HasAttribute: true}}
	concrete := attr
	concrete.Path.Endpoint, concrete.Path.HasEndpoint = 2, true
	noAttr := attr
	noAttr.Path.HasAttribute = false
	flagged := attr
	flagged.Path.WildcardPathFlags = 0x01

	cases := []struct {
		name    string
		req     WriteRequest
		members []datatype.EndpointNumber
		deny    map[uint16]bool
		want    contract.Status
		wrote   []uint16
	}{
		{"handleWriteRequest: MoreChunkedMessages with SuppressResponse", WriteRequest{SuppressResponse: true, MoreChunkedMessages: true, Writes: []AttributeWrite{attr}}, []datatype.EndpointNumber{2}, nil, contract.StatusInvalidAction, nil},
		{"handleWriteRequest: a TimedRequest flag mismatches", WriteRequest{SuppressResponse: true, TimedRequest: true, Writes: []AttributeWrite{attr}}, []datatype.EndpointNumber{2}, nil, contract.StatusTimedRequestMismatch, nil},
		// InteractionProtocolTest.ts:2105-2143 at 2fc8945be: an absent
		// SuppressResponse counts as true (InteractionServer.ts:410-413),
		// so a chunked one is refused as SuppressResponse with
		// MoreChunkedMessages; an explicit false is refused.
		{"writes a group write that leaves out SuppressResponse without answering it", WriteRequest{Writes: []AttributeWrite{attr}}, []datatype.EndpointNumber{2}, nil, contract.StatusSuccess, []uint16{2}},
		{"refuses a chunked group write that leaves out SuppressResponse", WriteRequest{MoreChunkedMessages: true, Writes: []AttributeWrite{attr}}, []datatype.EndpointNumber{2}, nil, contract.StatusInvalidAction, nil},
		{"refuses a group write with SuppressResponse false", WriteRequest{HasSuppressResponse: true, Writes: []AttributeWrite{attr}}, []datatype.EndpointNumber{2}, nil, contract.StatusInvalidAction, nil},
		{"process: group writes can not be concrete paths", WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{concrete}}, []datatype.EndpointNumber{2}, nil, contract.StatusInvalidAction, nil},
		{"process: writes before a concrete path have run", WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{attr, concrete}}, []datatype.EndpointNumber{2}, nil, contract.StatusInvalidAction, []uint16{2}},
		{"process: WildcardPathFlags are not allowed in write interactions", WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{flagged}}, []datatype.EndpointNumber{2}, nil, contract.StatusInvalidAction, nil},
		{"process: writes before a path with WildcardPathFlags have run", WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{attr, flagged}}, []datatype.EndpointNumber{2}, nil, contract.StatusInvalidAction, []uint16{2}},
		{"#writeEndpointForWildcard: clusterId and attributeId are required", WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{noAttr}}, []datatype.EndpointNumber{2}, nil, contract.StatusInvalidAction, nil},
		{"#processWildcard: no member endpoints, nothing written", WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{attr}}, nil, nil, contract.StatusSuccess, nil},
		{"#writeAttributeForWildcard: members only, denied skipped", WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{attr}}, []datatype.EndpointNumber{2, 3, 4}, map[uint16]bool{4: true}, contract.StatusSuccess, []uint16{2, 3}},
	}
	for _, tc := range cases {
		d := &groupFakeDispatcher{deny: tc.deny}
		if got := HandleGroupWrite(groupCtx(tc.members...), d, contract.SubjectOf(groupCtx(tc.members...)), tc.req).Status; got != tc.want {
			t.Errorf("%s: status %v, want %v", tc.name, got, tc.want)
		}
		if !slices.Equal(d.written, tc.wrote) {
			t.Errorf("%s: wrote %v, want %v", tc.name, d.written, tc.wrote)
		}
		for _, p := range d.acl {
			if p != 4 {
				t.Errorf("%s: write checked privilege %d, want the attribute's (4)", tc.name, p)
			}
		}
	}
	if got := HandleGroupWrite(context.Background(), &groupFakeDispatcher{}, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 7, FabricFiltered: true}, WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{attr}}).Status; got != contract.StatusSuccess {
		t.Errorf("write without a Group subject: %v", got)
	}
}

// TestGroupWriteSuppressResponsePresenceFromTheDecoder: the presence
// [HandleGroupWrite] reads comes from [UnmarshalWriteRequestTLV] — a group
// write on the wire without SuppressResponse and TimedRequest is written
// (InteractionProtocolTest.ts:2105-2117 at 2fc8945be), the same write with
// SuppressResponse false is refused (:2133-2144).
func TestGroupWriteSuppressResponsePresenceFromTheDecoder(t *testing.T) {
	t.Parallel()
	encode := func(suppress *bool) []byte {
		enc := tlv.NewEncoder()
		enc.StartStruct(tlv.AnonymousTag())
		if suppress != nil {
			enc.PutBool(tlv.ContextTag(tagWriteReqSuppressResponse), *suppress)
		}
		enc.StartArray(tlv.ContextTag(tagWriteReqWriteRequests))
		enc.StartStruct(tlv.AnonymousTag())
		ConcreteAttributePath{Cluster: 6, Attribute: 0x4001, HasCluster: true, HasAttribute: true}.MarshalTLV(enc, tlv.ContextTag(tagAttributeDataPath))
		enc.PutUint(tlv.ContextTag(tagAttributeDataValue), 1)
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	explicitFalse := false
	for _, tc := range []struct {
		name     string
		suppress *bool
		want     contract.Status
		wrote    []uint16
	}{
		{"absent", nil, contract.StatusSuccess, []uint16{2}},
		{"explicit false", &explicitFalse, contract.StatusInvalidAction, nil},
	} {
		req, err := UnmarshalWriteRequestTLV(tlv.NewDecoder(encode(tc.suppress)), nil)
		if err != nil {
			t.Fatalf("%s: decode: %v", tc.name, err)
		}
		d := &groupFakeDispatcher{}
		if got := HandleGroupWrite(groupCtx(2), d, contract.SubjectOf(groupCtx(2)), req).Status; got != tc.want {
			t.Errorf("%s: status %v, want %v", tc.name, got, tc.want)
		}
		if !slices.Equal(d.written, tc.wrote) {
			t.Errorf("%s: wrote %v, want %v", tc.name, d.written, tc.wrote)
		}
	}
}

// TestGroupWriteIsNeverTimed: a group write hands the dispatcher a peer's
// subject that is not timed, which is what the dispatcher's gate for
// attributes with the timed quality decides on; without a peer's subject the
// gate does not know and lets the write through. matter.js leaves such an
// attribute out on the wildcard path a group write takes
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:350-352 at
// 2fc8945be, `attribute.limits.timed && !this.session.timed`).
func TestGroupWriteIsNeverTimed(t *testing.T) {
	t.Parallel()
	attr := AttributeWrite{Path: ConcreteAttributePath{Cluster: 6, Attribute: 0x4001, HasCluster: true, HasAttribute: true}}
	d := &groupFakeDispatcher{}
	if got := HandleGroupWrite(groupCtx(2), d, contract.SubjectOf(groupCtx(2)), WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{attr}}).Status; got != contract.StatusSuccess {
		t.Fatalf("group write: status %v, want Success", got)
	}
	if !d.timedStamp.known || d.timedStamp.timed {
		t.Errorf("group write context: timed=%v known=%v, want timed=false known=true", d.timedStamp.timed, d.timedStamp.known)
	}
}
