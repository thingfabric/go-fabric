// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	acdef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/cluster/spec/groups"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// servedCluster is the manufacturer-specific cluster the fake dispatcher
// serves: attribute n reads as a string of sizes[n] bytes, command n
// answers with a blob of sizes[n] bytes.
const servedCluster datatype.ClusterID = 0xFFF1FC00

// oversized is a size no single message carries.
const oversized = 2000

// blob is a response payload of n bytes.
type blob int

func (b blob) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutOctets(tlv.ContextTag(0), bytes.Repeat([]byte{0xA5}, int(b)))
	_ = enc.EndContainer()
}

// fakeDispatcher is an [im.Dispatcher] over servedCluster on endpoint 1,
// plus Groups' AddGroup, recording the timed flag of each write and invoke.
type fakeDispatcher struct {
	paritytest.DispatcherCapabilities

	sizes map[uint32]int

	mu     sync.Mutex
	writes []bool
	timed  []bool
}

// Version implements [im.Dispatcher].
func (*fakeDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *fakeDispatcher) Read(_ context.Context, subject contract.Subject, p im.ConcreteAttributePath) []im.ReadResult {
	n, ok := d.sizes[uint32(p.Attribute)]
	if !ok || p.Cluster != servedCluster {
		return []im.ReadResult{{Path: p, Status: contract.StatusUnsupportedAttribute}}
	}
	return []im.ReadResult{{Path: p, Value: im.AttributeValue{Value: strings.Repeat("x", n)}, DataVersion: 7}}
}

func (d *fakeDispatcher) Write(ctx context.Context, subject contract.Subject, p im.ConcreteAttributePath, _ im.AttributeValue) []im.WriteResult {
	d.mu.Lock()
	d.writes = append(d.writes, subject.Timed)
	d.mu.Unlock()
	return []im.WriteResult{{Path: p, Status: contract.StatusSuccess}}
}

// CheckACL grants: the role's ACL is not what these tests are about, and
// a dispatcher without a checker denies.
func (*fakeDispatcher) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusSuccess
}

func (d *fakeDispatcher) Invoke(ctx context.Context, subject contract.Subject, p im.ConcreteCommandPath, _ any) im.InvokeResult {
	d.mu.Lock()
	d.timed = append(d.timed, subject.Timed)
	d.mu.Unlock()
	if p.Cluster == groups.ClusterID {
		return im.InvokeResult{Path: p, Response: groups.AddGroupResponse{GroupId: 1}}
	}
	return im.InvokeResult{Path: p, Response: blob(d.sizes[uint32(p.Command)])}
}

// serve builds the server of cfg over reg and installs it on s's manager.
func serve(t *testing.T, s *scripted, reg *interaction.Subscriptions, cfg interaction.ServerConfig) {
	t.Helper()
	srv, err := interaction.NewServer(reg, cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv.Register(s.mgr)
}

// TestNewServerRefusesIncompleteComposition: a server without the registry
// its reports go to, or without a dispatcher, is refused at construction.
func TestNewServerRefusesIncompleteComposition(t *testing.T) {
	t.Parallel()
	reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{})
	if _, err := interaction.NewServer(nil, interaction.ServerConfig{Dispatcher: &fakeDispatcher{}}); err == nil {
		t.Error("NewServer without Subscriptions: no error")
	}
	if _, err := interaction.NewServer(reg, interaction.ServerConfig{}); err == nil {
		t.Error("NewServer without Dispatcher or Dispatch: no error")
	}
}

// TestServerHandsReportsToItsSubscriptions: with the server installed, a
// first ReportData still reaches the registry — a report with data for the
// subscription is acknowledged and handed to Updated, a report for no or an
// unknown subscription is answered InvalidSubscription by it — and a
// SubscribeRequest or a StatusResponse is answered InvalidAction as without
// a server. The SubscribeRequest case is a role's without a Serve hook,
// the controller's, and a named divergence (by_design.md
// BD-Matter-Controller-NoIMServer): matter.js's InteractionServer serves it.
func TestServerHandsReportsToItsSubscriptions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, reg, c, _ := handlerRig(t)
		serve(t, s, reg, interaction.ServerConfig{Dispatcher: &fakeDispatcher{sizes: map[uint32]int{20: 10}}})
		updates := make(chan *interaction.Report, 4)
		subscribed(t, s, c, interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{onOff},
			Updated:    func(_ context.Context, r *interaction.Report) error { updates <- r; return nil },
		}, 5)
		<-updates // the priming report

		s.push(t, 0x7500, im.OpcodeReportData, pushedReport(t, 5, true, false, false, true))
		s.ackPushed(t, expectStatus(t, s, contract.StatusSuccess))
		r := <-updates
		if v, ok := r.Value(1, 6, 0); !ok || !v.El.Bool || r.SubscriptionID != 5 {
			t.Fatalf("pushed report through the server %+v", r)
		}
		s.push(t, 0x7501, im.OpcodeReportData, pushedReport(t, 0, true, false, false, true))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidSubscription))
		s.push(t, 0x7502, im.OpcodeReportData, pushedReport(t, 99, true, false, false, true))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidSubscription))
		sub := im.SubscribeRequest{MaxIntervalCeiling: 10, AttributeRequests: []im.ConcreteAttributePath{servedAttr(20)}}
		s.push(t, 0x7503, im.OpcodeSubscribeRequest, encode(t, func(e *tlv.Encoder) { sub.MarshalTLV(e, versiontest.IM()) }))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidAction))
		s.push(t, 0x7504, im.OpcodeStatusResponse, statusResponse(t, contract.StatusSuccess))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidAction))
	})
}

// serverRig is handlerRig with a fake dispatcher served.
func serverRig(t *testing.T, maxPaths int) (*scripted, *interaction.Subscriptions, *fakeDispatcher) {
	t.Helper()
	s, reg, _, _ := handlerRig(t)
	d := &fakeDispatcher{sizes: map[uint32]int{0: 400, 1: 400, 2: 400, 3: 400, 9: oversized, 10: 1500, 20: 10}}
	serve(t, s, reg, interaction.ServerConfig{Dispatcher: d, MaxPathsPerInvoke: maxPaths})
	return s, reg, d
}

func servedAttr(id uint32) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{Endpoint: 1, Cluster: servedCluster, Attribute: datatype.AttributeID(id), HasEndpoint: true, HasCluster: true, HasAttribute: true}
}

func servedCmd(id uint32) im.ConcreteCommandPath {
	return im.ConcreteCommandPath{Endpoint: 1, Cluster: servedCluster, Command: datatype.CommandID(id)}
}

func readRequest(t *testing.T, attrs ...datatype.AttributeID) []byte {
	t.Helper()
	req := im.ReadRequest{}
	for _, a := range attrs {
		req.AttributeRequests = append(req.AttributeRequests, servedAttr(uint32(a)))
	}
	return encode(t, func(e *tlv.Encoder) { req.MarshalTLV(e, versiontest.IM()) })
}

func writeRequest(t *testing.T, timed, suppress bool) []byte {
	t.Helper()
	req := im.WriteRequest{TimedRequest: timed, SuppressResponse: suppress, Writes: []im.AttributeWrite{{Path: servedAttr(20), Value: im.AttributeValue{Value: uint8(4)}}}}
	return encode(t, func(e *tlv.Encoder) { req.MarshalTLV(e, versiontest.IM(), wire.AttributeValueWriter) })
}

func invokeRequest(t *testing.T, timed, suppress bool, cmds ...uint32) []byte {
	t.Helper()
	req := im.InvokeRequest{TimedRequest: timed, SuppressResponse: suppress}
	for i, c := range cmds {
		req.Invokes = append(req.Invokes, im.CommandInvocation{Path: servedCmd(c), CommandRef: uint16(i), HasCommandRef: len(cmds) > 1})
	}
	return encode(t, func(e *tlv.Encoder) { im.MarshalInvokeRequestTLV(e, versiontest.IM(), req, wire.CommandFieldsWriter) })
}

func timedRequest(t *testing.T, ms uint16) []byte {
	t.Helper()
	return encode(t, func(e *tlv.Encoder) { im.TimedRequest{TimeoutMs: ms}.MarshalTLV(e, versiontest.IM()) })
}

// expectOpcode reads the next message and fails unless it is opcode.
func expectOpcode(t *testing.T, s *scripted, opcode uint8) msg {
	t.Helper()
	m := s.next(t)
	if m.proto.Opcode != opcode {
		t.Fatalf("answer opcode 0x%02X, want 0x%02X", m.proto.Opcode, opcode)
	}
	return m
}

func decodeReport(t *testing.T, b []byte) im.ReportData {
	t.Helper()
	rd, err := im.UnmarshalReportDataTLV(tlv.NewDecoder(b), wire.AttributeValueReader(spec.DefinitionsOf(versiontest.Profile())), nil)
	if err != nil {
		t.Fatal(err)
	}
	return rd
}

// decodeInvokeResponse decodes an InvokeResponse as a client does: the
// response's fields as a node tree. wire.CommandFieldsReader is the
// server's request reader; it refuses a response command's fields
// (AddGroupResponse) with INVALID_COMMAND, which fails the response.
func decodeInvokeResponse(t *testing.T, b []byte) im.InvokeResponse {
	t.Helper()
	resp, err := im.UnmarshalInvokeResponseTLV(tlv.NewDecoder(b), func(_ im.CommandPath, dec *tlv.Decoder, el tlv.Element) (any, error) {
		return spec.ReadContainer(dec, el)
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// TestServeRead: a read that fits is one suppressed report; a read over
// the session's payload goes out in chunks, each answered by the peer's
// StatusResponse, with an attribute no message carries reported as
// ResourceExhausted.
func TestServeRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := serverRig(t, 0)

		s.push(t, 0x7201, im.OpcodeReadRequest, readRequest(t, 20))
		m := expectOpcode(t, s, im.OpcodeReportData)
		rd := decodeReport(t, m.payload)
		if !rd.SuppressResponse || rd.MoreChunkedMessages || len(rd.Reports) != 1 {
			t.Fatalf("single report %+v", rd)
		}
		s.ackPushed(t, m)

		s.push(t, 0x7202, im.OpcodeReadRequest, readRequest(t, 0, 1, 9, 2, 3))
		var reports []im.AttributeReport
		for chunk := 0; ; chunk++ {
			m := expectOpcode(t, s, im.OpcodeReportData)
			rd := decodeReport(t, m.payload)
			reports = append(reports, rd.Reports...)
			if !rd.MoreChunkedMessages {
				if !rd.SuppressResponse || chunk == 0 {
					t.Fatalf("last chunk %d: %+v", chunk, rd)
				}
				s.ackPushed(t, m)
				break
			}
			s.continueOn(t, m, im.OpcodeStatusResponse, statusResponse(t, contract.StatusSuccess))
		}
		if len(reports) != 5 {
			t.Fatalf("%d reports over the chunks, want 5", len(reports))
		}
		if r := reports[2]; !r.IsStatus || r.Status.Status != contract.StatusResourceExhausted || r.Path.Attribute != 9 {
			t.Fatalf("oversized attribute reported %+v, want ResourceExhausted", r)
		}
	})
}

// TestServeReadAnswersForItsOwnNodeOnly: a served read knows the
// controller's node id on the session's fabric, so a concrete path that
// names another node is answered UnsupportedNode and read for nothing, as
// the device side answers it (matter.js AttributeReadResponse.ts:205-208
// at 2fc8945be); a path that names the controller is read.
func TestServeReadAnswersForItsOwnNodeOnly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := serverRig(t, 0)
		req := im.ReadRequest{}
		const others = 40
		for k := range others {
			p := servedAttr(20)
			p.Node, p.HasNode = datatype.NodeID(0xDEAD_0000_0000_0000+uint64(k)), true
			req.AttributeRequests = append(req.AttributeRequests, p)
		}
		own := servedAttr(20)
		own.Node, own.HasNode = 0x1111, true // the rig's local node id (helpers_test.go)
		req.AttributeRequests = append(req.AttributeRequests, own)
		s.push(t, 0x7301, im.OpcodeReadRequest, encode(t, func(e *tlv.Encoder) { req.MarshalTLV(e, versiontest.IM()) }))
		values, unsupported := 0, 0
		for {
			m := expectOpcode(t, s, im.OpcodeReportData)
			rd := decodeReport(t, m.payload)
			for _, r := range rd.Reports {
				switch {
				case !r.IsStatus:
					values++
				case r.Status.Status == contract.StatusUnsupportedNode:
					unsupported++
				}
			}
			if !rd.MoreChunkedMessages {
				s.ackPushed(t, m)
				break
			}
			s.continueOn(t, m, im.OpcodeStatusResponse, statusResponse(t, contract.StatusSuccess))
		}
		if values != 1 || unsupported != others {
			t.Fatalf("%d values and %d UnsupportedNode for %d paths naming other nodes and one naming the controller; want 1 and %d", values, unsupported, others, others)
		}
	})
}

// TestServeReadChunkRefused: a chunk the peer answers with a failure or
// with anything but a StatusResponse ends the report.
func TestServeReadChunkRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := serverRig(t, 0)

		s.push(t, 0x7211, im.OpcodeReadRequest, readRequest(t, 0, 1, 2, 3))
		m := expectOpcode(t, s, im.OpcodeReportData)
		if !decodeReport(t, m.payload).MoreChunkedMessages {
			t.Fatal("the first chunk announces no more")
		}
		s.continueOn(t, m, im.OpcodeStatusResponse, statusResponse(t, contract.StatusFailure))

		s.push(t, 0x7212, im.OpcodeReadRequest, readRequest(t, 0, 1, 2, 3))
		m = expectOpcode(t, s, im.OpcodeReportData)
		s.continueOn(t, m, im.OpcodeReadRequest, readRequest(t, 20))

		// The server goes on serving: the next exchange is answered.
		s.push(t, 0x7213, im.OpcodeReadRequest, readRequest(t, 20))
		if rd := decodeReport(t, expectOpcode(t, s, im.OpcodeReportData).payload); len(rd.Reports) != 1 || rd.MoreChunkedMessages {
			t.Fatalf("report after refused chunks %+v", rd)
		}
	})
}

// TestServeRefusals: an undecodable request is answered FAILURE, or the
// status its decode error carries, and nothing when it is a Write or an
// Invoke that asks to suppress its response — as the bridge answers it; a
// read path with a wildcard cluster is InvalidAction; without a Serve
// hook a SubscribeRequest stays with the report-only handler; the
// registry's own handler, registered again, takes the server's place.
func TestServeRefusals(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, reg, _ := serverRig(t, 0)
		garbage := []byte{0x15, 0x24}
		for i, op := range []uint8{im.OpcodeReadRequest, im.OpcodeWriteRequest, im.OpcodeInvokeRequest, im.OpcodeTimedRequest} {
			s.push(t, datatype.ExchangeID(0x7220+uint16(i)), op, garbage)
			s.ackPushed(t, expectStatus(t, s, contract.StatusFailure))
		}
		// A typed decode error answers its own status: an endpoint beyond
		// 16 bits is CONSTRAINT_ERROR.
		wide := encode(t, func(e *tlv.Encoder) {
			e.StartStruct(tlv.AnonymousTag())
			e.StartArray(tlv.ContextTag(0))
			e.StartList(tlv.AnonymousTag())
			e.PutUint(tlv.ContextTag(2), 70000)
			_ = e.EndContainer()
			_ = e.EndContainer()
			e.PutBool(tlv.ContextTag(3), true)
			_ = e.EndContainer()
		})
		s.push(t, 0x722B, im.OpcodeReadRequest, wide)
		s.ackPushed(t, expectStatus(t, s, contract.StatusConstraintError))
		// A Write and an Invoke that do not decode but ask to suppress
		// their response are answered with nothing.
		suppressed := encode(t, func(e *tlv.Encoder) {
			e.StartStruct(tlv.AnonymousTag())
			e.PutBool(tlv.ContextTag(0), true)
			_ = e.EndContainer()
		})
		for i, op := range []uint8{im.OpcodeWriteRequest, im.OpcodeInvokeRequest} {
			s.push(t, datatype.ExchangeID(0x722C+uint16(i)), op, suppressed)
			synctest.Wait()
			for done := false; !done; {
				select {
				case b := <-s.conn.ch:
					hdr, hl, err := message.UnmarshalHeader(b)
					if err != nil {
						t.Fatal(err)
					}
					plain, _, err := s.peer.Decrypt(&hdr, b[hl:])
					if err != nil {
						t.Fatal(err)
					}
					if proto, _, err := message.UnmarshalProtocolHeader(plain); err == nil && proto.ProtocolID == im.InteractionModelProtocolID {
						t.Fatalf("opcode 0x%02X: a suppressed request that does not decode was answered with opcode 0x%02X", op, proto.Opcode)
					}
				default:
					done = true
				}
			}
		}
		wild := im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{{Endpoint: 1, HasEndpoint: true, Attribute: 0, HasAttribute: true}}}
		s.push(t, 0x7228, im.OpcodeReadRequest, encode(t, func(e *tlv.Encoder) { wild.MarshalTLV(e, versiontest.IM()) }))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidAction))

		sub := im.SubscribeRequest{MaxIntervalCeiling: 10, AttributeRequests: []im.ConcreteAttributePath{servedAttr(20)}}
		s.push(t, 0x7229, im.OpcodeSubscribeRequest, encode(t, func(e *tlv.Encoder) { sub.MarshalTLV(e, versiontest.IM()) }))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidAction))

		reg.Register(s.mgr)
		s.push(t, 0x722A, im.OpcodeReadRequest, readRequest(t, 20))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidAction))
	})
}

// TestServeWrite: an untimed write is answered with a WriteResponse; a
// suppressed one with nothing; a write that claims a timed interaction
// the exchange did not open is TimedRequestMismatch.
func TestServeWrite(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, d := serverRig(t, 0)

		s.push(t, 0x7231, im.OpcodeWriteRequest, writeRequest(t, false, false))
		m := expectOpcode(t, s, im.OpcodeWriteResponse)
		resp, err := im.UnmarshalWriteResponseTLV(tlv.NewDecoder(m.payload))
		if err != nil || len(resp.Responses) != 1 || resp.Responses[0].Status.Status != contract.StatusSuccess {
			t.Fatalf("WriteResponse %+v, %v", resp, err)
		}
		s.ackPushed(t, m)

		s.push(t, 0x7232, im.OpcodeWriteRequest, writeRequest(t, false, true))
		s.push(t, 0x7233, im.OpcodeWriteRequest, writeRequest(t, true, false))
		s.ackPushed(t, expectStatus(t, s, contract.StatusTimedRequestMismatch))
		synctest.Wait()

		d.mu.Lock()
		defer d.mu.Unlock()
		if len(d.writes) != 2 || d.writes[0] || d.writes[1] {
			t.Fatalf("writes reached the dispatcher as %v, want two untimed", d.writes)
		}
	})
}

// TestServeChunkedWriteRefusedWhole: a chunked write — an ACL replace
// sent in two chunks — is refused whole with FAILURE at its first chunk:
// nothing of it reaches the dispatcher, so the list stays as it was rather
// than at its first chunk. The server answers one WriteRequest per
// exchange until ADR 0032's single session layer.
func TestServeChunkedWriteRefusedWhole(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, d := serverRig(t, 0)
		acl := im.ConcreteAttributePath{Endpoint: 0, Cluster: acdef.ClusterID, Attribute: acdef.AttrAcl, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		first := im.WriteRequest{MoreChunkedMessages: true, Writes: []im.AttributeWrite{
			{Path: acl, Value: im.AttributeValue{Value: spec.List[acdef.AccessControlEntryStruct]{}}},
		}}
		s.push(t, 0x7238, im.OpcodeWriteRequest, encode(t, func(e *tlv.Encoder) { first.MarshalTLV(e, versiontest.IM(), wire.AttributeValueWriter) }))
		s.ackPushed(t, expectStatus(t, s, contract.StatusFailure))
		synctest.Wait()

		d.mu.Lock()
		defer d.mu.Unlock()
		if len(d.writes) != 0 {
			t.Fatalf("%d writes of a refused chunked write reached the dispatcher, want none", len(d.writes))
		}
	})
}

// TestServeWriteEndedAtAnElement: a write whose element ends the
// interaction — a path with a numeric ListIndex, INVALID_ACTION — is
// answered with that status in a StatusResponse, the element before it
// written, nothing after it; a suppressed one with nothing. matter.js
// throws the StatusResponseError out of AttributeWriteResponse.process
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:62-96, :426-431 at
// 2fc8945be) and the messenger answers it as a StatusResponse unless the
// request suppressed its response (InteractionMessenger.ts:472-474,
// :331-336), as the device side does
// ([im.WriteResponse.Status]).
func TestServeWriteEndedAtAnElement(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, d := serverRig(t, 0)
		indexed := servedAttr(21)
		indexed.HasListIndex, indexed.ListIndex = true, 3
		ended := func(suppress bool) []byte {
			req := im.WriteRequest{SuppressResponse: suppress, Writes: []im.AttributeWrite{
				{Path: servedAttr(20), Value: im.AttributeValue{Value: uint8(4)}},
				{Path: indexed, Value: im.AttributeValue{Value: uint8(5)}},
				{Path: servedAttr(22), Value: im.AttributeValue{Value: uint8(6)}},
			}}
			return encode(t, func(e *tlv.Encoder) { req.MarshalTLV(e, versiontest.IM(), wire.AttributeValueWriter) })
		}

		s.push(t, 0x7235, im.OpcodeWriteRequest, ended(false))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidAction))
		s.push(t, 0x7236, im.OpcodeWriteRequest, ended(true))
		// A plain write after it: the first message on the wire answers it,
		// so the suppressed one was answered with nothing.
		s.push(t, 0x7237, im.OpcodeWriteRequest, writeRequest(t, false, false))
		s.ackPushed(t, expectOpcode(t, s, im.OpcodeWriteResponse))
		synctest.Wait()

		d.mu.Lock()
		defer d.mu.Unlock()
		if len(d.writes) != 3 {
			t.Fatalf("%d writes reached the dispatcher, want 3 (the element before the ended one, twice, and the plain write)", len(d.writes))
		}
	})
}

// TestServeInvoke: the response names its own command; a batch above
// MaxPathsPerInvoke is InvalidAction; a suppressed invoke is answered with
// nothing; a timed flag without a timed interaction is
// TimedRequestMismatch.
func TestServeInvoke(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, d := serverRig(t, 0)

		add := im.InvokeRequest{Invokes: []im.CommandInvocation{{
			Path:   im.ConcreteCommandPath{Endpoint: 1, Cluster: groups.ClusterID, Command: groups.CmdAddGroup},
			Fields: groups.AddGroupRequest{GroupId: 1, GroupName: "a"},
		}}}
		s.push(t, 0x7241, im.OpcodeInvokeRequest, encode(t, func(e *tlv.Encoder) { im.MarshalInvokeRequestTLV(e, versiontest.IM(), add, wire.CommandFieldsWriter) }))
		m := expectOpcode(t, s, im.OpcodeInvokeResponse)
		resp := decodeInvokeResponse(t, m.payload)
		if len(resp.Responses) != 1 || resp.Responses[0].Path.Command != groups.CmdAddGroupResponse {
			t.Fatalf("AddGroup answered %+v, want AddGroupResponse", resp)
		}
		s.ackPushed(t, m)

		s.push(t, 0x7242, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 0, 1))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidAction))

		s.push(t, 0x7243, im.OpcodeInvokeRequest, invokeRequest(t, false, true, 20))
		s.push(t, 0x7244, im.OpcodeInvokeRequest, invokeRequest(t, true, false, 20))
		s.ackPushed(t, expectStatus(t, s, contract.StatusTimedRequestMismatch))
		synctest.Wait()

		d.mu.Lock()
		defer d.mu.Unlock()
		if len(d.timed) != 2 {
			t.Fatalf("%d invokes reached the dispatcher, want 2", len(d.timed))
		}
	})
}

// blockingDispatcher is the fake dispatcher whose Invoke signals entered
// and returns once release is closed, whatever its context says.
type blockingDispatcher struct {
	*fakeDispatcher
	entered, release chan struct{}
}

// Version implements [im.Dispatcher].
func (*blockingDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *blockingDispatcher) Invoke(ctx context.Context, subject contract.Subject, p im.ConcreteCommandPath, f any) im.InvokeResult {
	close(d.entered)
	<-d.release
	return d.fakeDispatcher.Invoke(ctx, subject, p, f)
}

// TestServeBlockedAndAwaited: once the registry blocks new activity a
// request for the served endpoints is not dispatched — matter.js's
// InteractionServer ignores anything newly incoming then — and
// BlockNewActivity waits for a served request already running, as it
// waits for a report.
func TestServeBlockedAndAwaited(t *testing.T) {
	t.Parallel()
	t.Run("a request after BlockNewActivity is not dispatched", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s, reg, d := serverRig(t, 0)
			if err := reg.BlockNewActivity(t.Context()); err != nil {
				t.Fatal(err)
			}
			s.push(t, 0x7251, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 20))
			s.push(t, 0x7252, im.OpcodeReadRequest, readRequest(t, 20))
			synctest.Wait()
			d.mu.Lock()
			defer d.mu.Unlock()
			if len(d.timed) != 0 {
				t.Fatalf("%d invokes reached the dispatcher after BlockNewActivity, want 0", len(d.timed))
			}
		})
	})
	t.Run("BlockNewActivity waits for a served request in flight", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s, reg, _, _ := handlerRig(t)
			d := &blockingDispatcher{
				fakeDispatcher: &fakeDispatcher{sizes: map[uint32]int{20: 10}},
				entered:        make(chan struct{}),
				release:        make(chan struct{}),
			}
			serve(t, s, reg, interaction.ServerConfig{Dispatcher: d, MaxPathsPerInvoke: 1})
			s.push(t, 0x7253, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 20))
			<-d.entered
			blocked := make(chan error, 1)
			go func() { blocked <- reg.BlockNewActivity(t.Context()) }()
			synctest.Wait()
			select {
			case err := <-blocked:
				close(d.release)
				t.Fatalf("BlockNewActivity returned (%v) while a served invoke was running", err)
			default:
			}
			close(d.release)
			if err := <-blocked; err != nil {
				t.Fatal(err)
			}
		})
	})
}

// TestServeInvokeChunked: a batch whose responses exceed the session's
// payload goes out in chunks; a response no message carries becomes
// ResourceExhausted for its path; a refused chunk ends the response.
func TestServeInvokeChunked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := serverRig(t, 8)

		s.push(t, 0x7251, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 0, 1, 9, 2, 3))
		var entries []im.InvokeResponseEntry
		for chunk := 0; ; chunk++ {
			m := expectOpcode(t, s, im.OpcodeInvokeResponse)
			resp := decodeInvokeResponse(t, m.payload)
			entries = append(entries, resp.Responses...)
			if !resp.MoreChunkedMessages {
				if chunk == 0 {
					t.Fatal("one chunk")
				}
				s.ackPushed(t, m)
				break
			}
			s.continueOn(t, m, im.OpcodeStatusResponse, statusResponse(t, contract.StatusSuccess))
		}
		if len(entries) != 5 {
			t.Fatalf("%d responses over the chunks, want 5", len(entries))
		}
		if e := entries[2]; !e.IsStatus || e.Status.Status != contract.StatusResourceExhausted || e.Path.Command != 9 || e.CommandRef != 2 {
			t.Fatalf("oversized response %+v, want ResourceExhausted with its ref", e)
		}

		s.push(t, 0x7252, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 0, 1, 2, 3))
		m := expectOpcode(t, s, im.OpcodeInvokeResponse)
		s.continueOn(t, m, im.OpcodeStatusResponse, statusResponse(t, contract.StatusBusy))
		s.push(t, 0x7253, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 20))
		if resp := decodeInvokeResponse(t, expectOpcode(t, s, im.OpcodeInvokeResponse).payload); len(resp.Responses) != 1 {
			t.Fatalf("response after a refused chunk %+v", resp)
		}
	})
}

// TestServeInvokeLargeResponse: a response above the session's payload size
// that a datagram still carries is sent whole, alone in its message — as the
// bridge's server and matter.js send it — and not replaced by
// ResourceExhausted, whether its command came alone or in a batch.
func TestServeInvokeLargeResponse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := serverRig(t, 8)
		s.push(t, 0x7251, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 10))
		m := expectOpcode(t, s, im.OpcodeInvokeResponse)
		if resp := decodeInvokeResponse(t, m.payload); len(resp.Responses) != 1 || resp.Responses[0].IsStatus || len(m.payload) < 1500 {
			t.Fatalf("a lone response of 1500 bytes: %d bytes on the wire, %+v", len(m.payload), resp.Responses)
		}
		s.ackPushed(t, m)

		s.push(t, 0x7252, im.OpcodeInvokeRequest, invokeRequest(t, false, false, 0, 10))
		m = expectOpcode(t, s, im.OpcodeInvokeResponse)
		if resp := decodeInvokeResponse(t, m.payload); !resp.MoreChunkedMessages || len(resp.Responses) != 1 {
			t.Fatalf("the first message of the batch: %+v", resp)
		}
		s.continueOn(t, m, im.OpcodeStatusResponse, statusResponse(t, contract.StatusSuccess))
		m = expectOpcode(t, s, im.OpcodeInvokeResponse)
		if resp := decodeInvokeResponse(t, m.payload); resp.MoreChunkedMessages || len(resp.Responses) != 1 || resp.Responses[0].IsStatus {
			t.Fatalf("the large response of the batch: %+v", resp)
		}
		s.ackPushed(t, m)
	})
}

// TestServeTimed: a TimedRequest is answered Success and the write or
// invoke it announces runs timed; another message after it is
// InvalidAction, a request that is not marked timed TimedRequestMismatch;
// after a window that closed without a request the server still answers a
// read on another exchange.
func TestServeTimed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, d := serverRig(t, 0)

		s.push(t, 0x7261, im.OpcodeTimedRequest, timedRequest(t, 500))
		st := expectStatus(t, s, contract.StatusSuccess)
		s.continueOn(t, st, im.OpcodeWriteRequest, writeRequest(t, true, false))
		s.ackPushed(t, expectOpcode(t, s, im.OpcodeWriteResponse))

		s.push(t, 0x7262, im.OpcodeTimedRequest, timedRequest(t, 500))
		st = expectStatus(t, s, contract.StatusSuccess)
		s.continueOn(t, st, im.OpcodeInvokeRequest, invokeRequest(t, true, false, 20))
		s.ackPushed(t, expectOpcode(t, s, im.OpcodeInvokeResponse))

		s.push(t, 0x7263, im.OpcodeTimedRequest, timedRequest(t, 500))
		st = expectStatus(t, s, contract.StatusSuccess)
		s.continueOn(t, st, im.OpcodeWriteRequest, writeRequest(t, false, false))
		s.ackPushed(t, expectStatus(t, s, contract.StatusTimedRequestMismatch))

		s.push(t, 0x7264, im.OpcodeTimedRequest, timedRequest(t, 500))
		st = expectStatus(t, s, contract.StatusSuccess)
		s.continueOn(t, st, im.OpcodeReadRequest, readRequest(t, 20))
		s.ackPushed(t, expectStatus(t, s, contract.StatusInvalidAction))

		s.push(t, 0x7265, im.OpcodeTimedRequest, timedRequest(t, 250))
		s.ackPushed(t, expectStatus(t, s, contract.StatusSuccess))
		s.clock.waitTimer(t, 250*time.Millisecond)
		s.clock.Advance(250 * time.Millisecond)
		synctest.Wait()

		s.push(t, 0x7266, im.OpcodeReadRequest, readRequest(t, 20))
		s.ackPushed(t, expectOpcode(t, s, im.OpcodeReportData))

		d.mu.Lock()
		defer d.mu.Unlock()
		if len(d.writes) != 1 || !d.writes[0] || len(d.timed) != 1 || !d.timed[0] {
			t.Fatalf("writes %v, invokes %v; want one timed each", d.writes, d.timed)
		}
	})
}

// TestReportValues: a report's values of one cluster, by attribute id, a
// later value replacing an earlier one; a nil report has none.
func TestReportValues(t *testing.T) {
	t.Parallel()
	node := func(v uint64) spec.Node { return spec.Node{El: tlv.Element{Type: tlv.TypeUnsignedInt1, Uint: v}} }
	path := func(ep datatype.EndpointNumber, cl datatype.ClusterID, attr datatype.AttributeID) im.ConcreteAttributePath {
		return im.ConcreteAttributePath{Endpoint: ep, Cluster: cl, Attribute: attr}
	}
	r := &interaction.Report{Version: versiontest.Profile(), Attributes: []interaction.AttributeData{
		{Path: path(1, 6, 0), Value: node(1)},
		{Path: path(1, 8, 0), Value: node(2)},
		{Path: path(2, 6, 0), Value: node(3)},
		{Path: path(1, 6, 0), Value: node(4)},
		{Path: path(1, 6, 1), Value: node(5)},
	}}
	v := r.Values(1, 6)
	if len(v.Nodes) != 2 || v.Nodes[0].El.Uint != 4 || v.Nodes[1].El.Uint != 5 {
		t.Fatalf("values %+v", v)
	}
	var none *interaction.Report
	if len(none.Values(1, 6).Nodes) != 0 || len(r.Values(3, 6).Nodes) != 0 {
		t.Fatal("values from no report")
	}
}

// lazyDispatcher is fakeDispatcher with the attribute path checker the
// device's dispatcher has, counting its reads.
type lazyDispatcher struct {
	*fakeDispatcher
	reads atomic.Int32
}

// Version implements [im.Dispatcher].
func (*lazyDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *lazyDispatcher) Read(ctx context.Context, subject contract.Subject, p im.ConcreteAttributePath) []im.ReadResult {
	d.reads.Add(1)
	return d.fakeDispatcher.Read(ctx, subject, p)
}

func (d *lazyDispatcher) AttributePathStatus(_ context.Context, subject contract.Subject, p im.ConcreteAttributePath) contract.Status {
	if _, ok := d.sizes[uint32(p.Attribute)]; !ok || p.Cluster != servedCluster {
		return contract.StatusUnsupportedAttribute
	}
	return contract.StatusSuccess
}

// TestServeReadGeneratesChunkByChunk: a served read whose report exceeds
// one message is generated as it is sent — the first chunk goes out
// before the paths behind it are read, the next only after the peer's
// StatusResponse — and each path is read once. matter.js fills a message
// from the read response's generator and awaits the chunk's send before
// it pulls further (InteractionMessenger.ts:484-524, :569 at 2fc8945be).
func TestServeReadGeneratesChunkByChunk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, reg, _, _ := handlerRig(t)
		d := &lazyDispatcher{fakeDispatcher: &fakeDispatcher{sizes: map[uint32]int{0: 400, 1: 400, 2: 400, 3: 400, 4: 400, 5: 400}}}
		serve(t, s, reg, interaction.ServerConfig{Dispatcher: d})
		s.push(t, 0x7401, im.OpcodeReadRequest, readRequest(t, 0, 1, 2, 3, 4, 5))
		reports := 0
		for chunk := 0; ; chunk++ {
			m := expectOpcode(t, s, im.OpcodeReportData)
			rd := decodeReport(t, m.payload)
			reports += len(rd.Reports)
			if chunk == 0 {
				// The chunker reads one report past the chunk that filled.
				if n := int(d.reads.Load()); n > reports+1 || n >= 6 {
					t.Fatalf("%d paths read when the first chunk of %d reports went out, want the read to wait", n, reports)
				}
			}
			if !rd.MoreChunkedMessages {
				s.ackPushed(t, m)
				break
			}
			s.continueOn(t, m, im.OpcodeStatusResponse, statusResponse(t, contract.StatusSuccess))
		}
		if reports != 6 || d.reads.Load() != 6 {
			t.Fatalf("%d reports from %d reads, want 6 from 6", reports, d.reads.Load())
		}
	})
}

// TestServeRefusesANonCASESession: a request a peer opens on a session
// that is not CASE — a commissionee's PASE session carries no fabric, and
// a session that names no peer node has no subject — is answered
// UnsupportedAccess before anything is dispatched, whatever the
// dispatcher's ACL would say.
func TestServeRefusesANonCASESession(t *testing.T) {
	t.Parallel()
	for _, sess := range []struct {
		name   string
		fabric datatype.FabricIndex
		peer   datatype.NodeID
	}{{"no fabric", 0, 0x2222}, {"no peer node", 1, 0}} {
		testServeRefusesOn(t, sess.name, sess.fabric, sess.peer)
	}
}

func testServeRefusesOn(t *testing.T, session string, fabric datatype.FabricIndex, peerNode datatype.NodeID) {
	t.Helper()
	for name, req := range map[string]struct {
		opcode  uint8
		payload func(t *testing.T) []byte
	}{
		"read":   {im.OpcodeReadRequest, func(t *testing.T) []byte { t.Helper(); return readRequest(t, 20) }},
		"write":  {im.OpcodeWriteRequest, func(t *testing.T) []byte { t.Helper(); return writeRequest(t, false, false) }},
		"invoke": {im.OpcodeInvokeRequest, func(t *testing.T) []byte { t.Helper(); return invokeRequest(t, false, false, 20) }},
		"timed":  {im.OpcodeTimedRequest, func(t *testing.T) []byte { t.Helper(); return timedRequest(t, 1000) }},
	} {
		t.Run(session+"/"+name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newScriptedFor(t, nil, fabric, peerNode)
				reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
				reg.Register(s.mgr)
				t.Cleanup(func() { s.mgr.SetProtocolHandler(im.InteractionModelProtocolID, nil) })
				d := &fakeDispatcher{sizes: map[uint32]int{20: 10}}
				serve(t, s, reg, interaction.ServerConfig{Dispatcher: d})
				s.push(t, 0x7301, req.opcode, req.payload(t))
				expectStatus(t, s, contract.StatusUnsupportedAccess)
				d.mu.Lock()
				defer d.mu.Unlock()
				if len(d.writes)+len(d.timed) != 0 {
					t.Fatalf("dispatched %d writes and %d invokes on a session with %s", len(d.writes), len(d.timed), session)
				}
			})
		})
	}
}

// TestServeHandsOver: a request goes to the role's own server, the
// request as it arrived and the exchange it arrived on; the exchange closes
// once the hook returned, an error of the hook answered with nothing more.
// matter.js's one server serves it on every session
// (packages/node/src/node/server/InteractionServer.ts:240-268 at 2fc8945be).
func TestServeHandsOver(t *testing.T) {
	t.Parallel()
	request := func(t *testing.T) []byte {
		t.Helper()
		sub := im.SubscribeRequest{MaxIntervalCeiling: 10, AttributeRequests: []im.ConcreteAttributePath{servedAttr(20)}}
		return encode(t, func(e *tlv.Encoder) { sub.MarshalTLV(e, versiontest.IM()) })
	}
	type call struct {
		session *exchange.Session
		payload []byte
	}
	rig := func(t *testing.T, s *scripted, answer error) (*interaction.Subscriptions, *[]call) {
		t.Helper()
		var calls []call
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		serve(t, s, reg, interaction.ServerConfig{Dispatcher: &fakeDispatcher{}, Serve: func(ctx context.Context, x *exchange.Exchange, _ uint8, payload []byte) error {
			calls = append(calls, call{x.Session(), slices.Clone(payload)})
			if refused := answer; refused != nil {
				answer = nil // the next request is served
				return refused
			}
			return x.Send(ctx, im.OpcodeSubscribeResponse, []byte{0x15, 0x18}, exchange.SendOptions{ExpectAckOnly: true})
		}})
		return reg, &calls
	}
	t.Run("served", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newScripted(t)
			_, calls := rig(t, s, nil)
			payload := request(t)
			s.push(t, 0x7601, im.OpcodeSubscribeRequest, payload)
			s.ackPushed(t, expectOpcode(t, s, im.OpcodeSubscribeResponse))
			synctest.Wait()
			if len(*calls) != 1 || (*calls)[0].session != s.session || !bytes.Equal((*calls)[0].payload, payload) {
				t.Fatalf("the hook got %+v, want the request once on its session", *calls)
			}
		})
	})
	t.Run("an error is answered with nothing more", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newScripted(t)
			_, calls := rig(t, s, errors.New("test: refused"))
			s.push(t, 0x7602, im.OpcodeSubscribeRequest, request(t))
			synctest.Wait()
			s.push(t, 0x7603, im.OpcodeSubscribeRequest, request(t))
			s.ackPushed(t, expectOpcode(t, s, im.OpcodeSubscribeResponse)) // the next answer, nothing before it
			synctest.Wait()
			if len(*calls) != 2 {
				t.Fatalf("%d calls", len(*calls))
			}
		})
	})
	t.Run("a session without a CASE subject", func(t *testing.T) {
		t.Parallel()
		for _, subject := range []struct {
			fabric datatype.FabricIndex
			node   datatype.NodeID
		}{{0, 0x2222}, {1, 0}} {
			synctest.Test(t, func(t *testing.T) {
				s := newScriptedFor(t, nil, subject.fabric, subject.node)
				_, calls := rig(t, s, nil)
				s.push(t, 0x7604, im.OpcodeSubscribeRequest, request(t))
				expectStatus(t, s, contract.StatusUnsupportedAccess)
				synctest.Wait()
				if len(*calls) != 0 {
					t.Fatalf("fabric %d, node %#x reached the hook", subject.fabric, subject.node)
				}
			})
		}
	})
	t.Run("after BlockNewActivity", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s := newScripted(t)
			reg, calls := rig(t, s, nil)
			if err := reg.BlockNewActivity(t.Context()); err != nil {
				t.Fatal(err)
			}
			s.push(t, 0x7605, im.OpcodeSubscribeRequest, request(t))
			synctest.Wait()
			if len(*calls) != 0 {
				t.Fatal("a request after BlockNewActivity reached the hook")
			}
		})
	})
}
