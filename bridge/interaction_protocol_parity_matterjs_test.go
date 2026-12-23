// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// Commands of scriptedOnOff beyond OnOff's own: one that fails, one that
// answers with a response command, one that answers BUSY.
const (
	cmdThrows       datatype.CommandID = 0x40
	cmdData         datatype.CommandID = 0x41
	cmdDataResponse uint32             = 0x42
	cmdBusy         datatype.CommandID = 0x43
)

// scriptedOnOff is an OnOff server whose extra commands play the
// behaviours InteractionProtocolTest.ts gives EventedOnOffServer through
// its event handlers.
type scriptedOnOff struct {
	mu       sync.Mutex
	on       bool
	dataRuns int // cmdData invocations: the effect a response command had
}

func (s *scriptedOnOff) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if attrID == 0x0000 {
		return s.on, true
	}
	return nil, false
}

func (s *scriptedOnOff) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return nil, errors.New("read-only")
}

// busyError is a StatusResponseError(Busy) (im.StatusCodeError).
type busyError struct{}

func (busyError) Error() string                     { return "Sorry so swamped" }
func (busyError) MatterStatusCode() contract.Status { return contract.StatusBusy }

// dataResponse is a response command payload (spec.ResponsePayload).
type dataResponse struct{}

func (dataResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	_ = enc.EndContainer()
}

func (dataResponse) ResponseCommand() (clusterID datatype.ClusterID, commandID datatype.CommandID) {
	return 0x0006, datatype.CommandID(cmdDataResponse)
}

func (s *scriptedOnOff) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch cmdID {
	case 0x00:
		s.on = false
	case 0x01:
		s.on = true
	case cmdThrows:
		return nil, errors.New("boom")
	case cmdData:
		s.dataRuns++
		return dataResponse{}, nil
	case cmdBusy:
		return nil, busyError{}
	default:
		return nil, errors.New("unknown command")
	}
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *scriptedOnOff) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0x0006, []datatype.AttributeID{0x0000}...)
	d.AcceptedCommands = []datatype.CommandID{0x00, 0x01, cmdThrows, cmdData, cmdBusy}
	d.GeneratedCommands = []datatype.CommandID{datatype.CommandID(cmdDataResponse)}
	d.Reportable = []datatype.AttributeID{0x0000}
	return d
}

func (s *scriptedOnOff) isOn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.on
}

func (s *scriptedOnOff) dataCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dataRuns
}

type scriptedSource struct{ srv *scriptedOnOff }

func (scriptedSource) MatterDeviceType() datatype.DeviceTypeID { return 0x0100 }
func (s scriptedSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{s.srv}
}

// newScriptedHarness is a secure harness with one OnOff light of
// scriptedOnOff, the controller holding Administer.
func newScriptedHarness(t *testing.T) (*secureHarness, *scriptedOnOff, uint16) {
	t.Helper()
	srv := &scriptedOnOff{}
	h := newSecureHarnessWith(t, func(*store.Store, datatype.FabricIndex) (Snapshotter, []contract.ClusterServer) {
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		specs := []endpoint.Spec{{StableKey: endpoint.StringKey("light"), DeviceType: 0x0100, FriendlyName: "Light", Source: scriptedSource{srv}}}
		return func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "lights", Endpoints: specs}})
		}, nil
	})
	h.allowAll()
	bridged := h.bridge.Topology().Bridged()
	if len(bridged) != 1 {
		t.Fatalf("%d bridged endpoints, want 1", len(bridged))
	}
	return h, srv, uint16(bridged[0].ID)
}

// invokeEntry is one CommandDataIB of an InvokeRequest; fields nil omits
// CommandFields.
type invokeEntry struct {
	cmd    datatype.CommandID
	fields bool
	ref    uint16
	hasRef bool
}

func encodeInvokeEntries(t *testing.T, suppress bool, ep datatype.EndpointNumber, entries ...invokeEntry) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutBool(tlv.ContextTag(0), suppress)
	enc.PutBool(tlv.ContextTag(1), false)
	enc.StartArray(tlv.ContextTag(2))
	for _, e := range entries {
		enc.StartStruct(tlv.AnonymousTag())
		im.ConcreteCommandPath{Endpoint: ep, Cluster: 0x0006, Command: e.cmd}.MarshalTLV(enc, tlv.ContextTag(0))
		if e.fields {
			enc.StartStruct(tlv.ContextTag(1))
			_ = enc.EndContainer()
		}
		if e.hasRef {
			enc.PutUint(tlv.ContextTag(2), uint64(e.ref))
		}
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
	enc.PutUint(tlv.ContextTag(0xFF), 12)
	_ = enc.EndContainer()
	body, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// invokeResponses decodes an InvokeResponseMessage into its InvokeResponseIBs.
func invokeResponses(t *testing.T, payload []byte) []tlvNode {
	t.Helper()
	return decodeTLVTree(t, payload).mustChild(t, 1).Children
}

// TestInteractionProtocolBridgeParityMatterJS ports the invoke cases of
// matter.js packages/node/test/endpoint/server/InteractionProtocolTest.ts
// at effbe2151 that need a scripted command server or a group message.
// matter.js scripts EventedOnOffServer through its onCalled/onOff$Changing
// events; scriptedOnOff answers the same way through its extra commands.
func TestInteractionProtocolBridgeParityMatterJS(t *testing.T) {
	t.Parallel()

	// InteractionProtocolTest.ts:2242-2254 at effbe2151: a CommandDataIB
	// without CommandFields runs the command.
	t.Run("invoke command with no args", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			h, srv, ep := newScriptedHarness(t)
			op, payload, ok := h.exchange(im.OpcodeInvokeRequest, encodeInvokeEntries(t, false, datatype.EndpointNumber(ep), invokeEntry{cmd: 0x01}))
			if !ok || op != im.OpcodeInvokeResponse {
				t.Fatalf("reply opcode 0x%02X (ok=%v), want InvokeResponse", op, ok)
			}
			st := invokeResponses(t, payload)[0].mustChild(t, 1).mustChild(t, 1).mustChild(t, 0).El.Uint
			if contract.Status(st) != contract.StatusSuccess || !srv.isOn() {
				t.Fatalf("status %d, on %v, want SUCCESS and on", st, srv.isOn())
			}
		})
	})

	// InteractionProtocolTest.ts:2433-2450 at effbe2151: under
	// SuppressResponse a command that fails sends nothing and changes
	// nothing.
	t.Run("sends no response under SuppressResponse when a command throws", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			h, srv, ep := newScriptedHarness(t)
			if op, _, ok := h.exchange(im.OpcodeInvokeRequest, encodeInvokeEntries(t, true, datatype.EndpointNumber(ep), invokeEntry{cmd: cmdThrows, fields: true})); ok {
				t.Fatalf("reply opcode 0x%02X, want none", op)
			}
			if srv.isOn() {
				t.Fatal("state changed")
			}
		})
	})

	// InteractionProtocolTest.ts:2452-2465 at effbe2151: a command
	// without a response payload runs, and nothing is sent.
	t.Run("sends no response under SuppressResponse when only a status is generated", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			h, srv, ep := newScriptedHarness(t)
			if op, _, ok := h.exchange(im.OpcodeInvokeRequest, encodeInvokeEntries(t, true, datatype.EndpointNumber(ep), invokeEntry{cmd: 0x01, fields: true})); ok {
				t.Fatalf("reply opcode 0x%02X, want none", op)
			}
			if !srv.isOn() {
				t.Fatal("command did not run")
			}
		})
	})

	// InteractionProtocolTest.ts:2467-2481 at effbe2151 (#5011, matter.js
	// 8addfb158): a batch of a status-only command (ref 0) and one that
	// generates a CommandDataIB (ref 1) runs both and sends nothing. It
	// replaces db021da0's two cases that held the response for the
	// CommandDataIB.
	t.Run("sends no response under SuppressResponse when a CommandDataIB is generated", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			h, srv, ep := newScriptedHarness(t)
			if op, _, ok := h.exchange(im.OpcodeInvokeRequest, encodeInvokeEntries(t, true, datatype.EndpointNumber(ep),
				invokeEntry{cmd: 0x01, fields: true, ref: 0, hasRef: true},
				invokeEntry{cmd: cmdData, fields: true, ref: 1, hasRef: true})); ok {
				t.Fatalf("reply opcode 0x%02X, want none", op)
			}
			if !srv.isOn() || srv.dataCalls() != 1 {
				t.Fatalf("on %v, data command runs %d, want on and 1", srv.isOn(), srv.dataCalls())
			}
		})
	})

	// InteractionProtocolTest.ts:2496-2511 at effbe2151: a
	// StatusResponseError(Busy) is the command's BUSY status.
	t.Run("handles StatusResponseError gracefully", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			h, _, ep := newScriptedHarness(t)
			op, payload, ok := h.exchange(im.OpcodeInvokeRequest, encodeInvokeEntries(t, false, datatype.EndpointNumber(ep), invokeEntry{cmd: cmdBusy, fields: true}))
			if !ok || op != im.OpcodeInvokeResponse {
				t.Fatalf("reply opcode 0x%02X (ok=%v), want InvokeResponse", op, ok)
			}
			st := invokeResponses(t, payload)[0].mustChild(t, 1).mustChild(t, 1).mustChild(t, 0).El.Uint
			if contract.Status(st) != contract.StatusBusy {
				t.Fatalf("status 0x%02X, want BUSY", st)
			}
		})
	})

	// InteractionProtocolTest.ts:2665-2692 and
	// InteractionProtocolTest.ts:2694-2713 at effbe2151: a group invoke that
	// ran but whose command answered a non-success status reports AccessAllowed true, and the
	// source address of its own message (Groupcast §11.27.7.6.3).
	t.Run("group invoke reports accessAllowed:true when the dispatched command returns a non-Success status", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			src := net.ParseIP("fd00::7")
			path := im.WildcardCommandPath{Cluster: 6, Command: 1}
			ran := im.InvokeResult{Path: im.ConcreteCommandPath{Endpoint: 3, Cluster: 6, Command: 1}, Status: contract.StatusBusy}
			evs := invokeOutcomeEvents(&groups.Message{FabricIndex: 1, GroupID: 7, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{3}}, src,
				im.GroupInvokeReport{Processed: true, Requested: []im.WildcardCommandPath{path}, Dispatched: []im.InvokeResult{ran}})
			if len(evs) != 1 || evs[0].AccessAllowed == nil || !*evs[0].AccessAllowed {
				t.Fatalf("events %+v, want one with AccessAllowed true", evs)
			}
			if !evs[0].SourceIP.Equal(src) {
				t.Fatalf("source %v, want %v", evs[0].SourceIP, src)
			}
		})
	})
}

// TestChunkedWriteAcrossMessagesParityMatterJS ports matter.js
// packages/node/test/endpoint/server/InteractionProtocolTest.ts:1495-1617
// at effbe2151 ("write chunked array values across multiple messages"): the
// REPLACE-ALL of an empty ACL in the first WriteRequest (MoreChunkedMessages)
// and two appends (ListIndex null) in the second, on one exchange, are
// answered by one WriteResponse each — one status, then two — and leave
// both entries with the session's fabric index.
func TestChunkedWriteAcrossMessagesParityMatterJS(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		gh := newGroupcastHarness(t, 1)
		aclPath := func(appendEntry bool) im.ConcreteAttributePath {
			return im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x001F, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true, HasListIndex: appendEntry, ListAppend: appendEntry}
		}
		entry := func(enc *tlv.Encoder, tag tlv.Tag, privilege, authMode, subject uint64) {
			enc.StartStruct(tag)
			enc.PutUint(tlv.ContextTag(1), privilege)
			enc.PutUint(tlv.ContextTag(2), authMode)
			if subject != 0 {
				enc.StartArray(tlv.ContextTag(3))
				enc.PutUint(tlv.AnonymousTag(), subject)
				_ = enc.EndContainer()
			} else {
				enc.PutNull(tlv.ContextTag(3))
			}
			enc.PutNull(tlv.ContextTag(4))
			enc.PutUint(tlv.ContextTag(254), 7) // overwritten by the session's fabric
			_ = enc.EndContainer()
		}
		chunk := func(more bool, data func(enc *tlv.Encoder)) []byte {
			enc := tlv.NewEncoder()
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutBool(tlv.ContextTag(0), false)
			enc.PutBool(tlv.ContextTag(1), false)
			enc.StartArray(tlv.ContextTag(2))
			data(enc)
			_ = enc.EndContainer()
			enc.PutBool(tlv.ContextTag(3), more)
			enc.PutUint(tlv.ContextTag(0xFF), 12)
			_ = enc.EndContainer()
			body, err := enc.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			return body
		}
		first := chunk(true, func(enc *tlv.Encoder) {
			enc.StartStruct(tlv.AnonymousTag())
			aclPath(false).MarshalTLV(enc, tlv.ContextTag(1))
			enc.StartArray(tlv.ContextTag(2))
			_ = enc.EndContainer()
			_ = enc.EndContainer()
		})
		second := chunk(false, func(enc *tlv.Encoder) {
			for _, e := range []struct{ privilege, authMode, subject uint64 }{{5, 2, uint64(harnessControllerNodeID)}, {1, 3, 0}} {
				enc.StartStruct(tlv.AnonymousTag())
				aclPath(true).MarshalTLV(enc, tlv.ContextTag(1))
				entry(enc, tlv.ContextTag(2), e.privilege, e.authMode, e.subject)
				_ = enc.EndContainer()
			}
		})
		const xid = 0x7000
		statuses := func(payload []byte) []uint64 {
			children := decodeTLVTree(t, payload).mustChild(t, 0).Children
			out := make([]uint64, 0, len(children))
			for _, st := range children {
				out = append(out, st.mustChild(t, 1).mustChild(t, 0).El.Uint)
			}
			return out
		}
		op, payload, ok := gh.exchangeOn(xid, im.OpcodeWriteRequest, first)
		if !ok || op != im.OpcodeWriteResponse {
			t.Fatalf("first chunk answered 0x%02X (ok=%v), want WriteResponse", op, ok)
		}
		if got := statuses(payload); len(got) != 1 || got[0] != 0 {
			t.Fatalf("first WriteResponse statuses %v, want one SUCCESS", got)
		}
		op, payload, ok = gh.exchangeOn(xid, im.OpcodeWriteRequest, second)
		if !ok || op != im.OpcodeWriteResponse {
			t.Fatalf("second chunk answered 0x%02X (ok=%v), want WriteResponse", op, ok)
		}
		if got := statuses(payload); len(got) != 2 || got[0] != 0 || got[1] != 0 {
			t.Fatalf("second WriteResponse statuses %v, want two SUCCESS", got)
		}
		acl, err := gh.store.ListACL(context.Background(), gh.fabric)
		if err != nil || len(acl) != 2 {
			t.Fatalf("ACL %+v (%v), want two entries", acl, err)
		}
		for _, e := range acl {
			if e.FabricIndex != gh.fabric {
				t.Fatalf("entry %+v, want the session's fabric %d", e, gh.fabric)
			}
		}
	})
}

// TestEmptyWriteRequestAnsweredFailureParityMatterJS ports matter.js
// packages/node/test/endpoint/server/InteractionProtocolTest.ts "answers a
// write request without AttributeDataIBs with FAILURE and releases the held
// attribute" (matter.js 7d45b4db6, at effbe2151): a WriteRequest without
// AttributeDataIBs is answered with a StatusResponse FAILURE, the last
// message of a chunked write included, and the attribute the write's first
// chunk held is written by the next write (writeRequests,
// InteractionServer.ts:555-563).
// matter.js writes BasicInformation's NodeLabel; this harness writes the
// GroupKeyMap (an empty list), the writable attribute it serves.
func TestEmptyWriteRequestAnsweredFailureParityMatterJS(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		gh := newGroupcastHarness(t, 1)
		groupKeyMap := im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x003F, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		write := func(more, value bool) []byte {
			enc := tlv.NewEncoder()
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutBool(tlv.ContextTag(0), false)
			enc.PutBool(tlv.ContextTag(1), false)
			enc.StartArray(tlv.ContextTag(2))
			if value {
				enc.StartStruct(tlv.AnonymousTag())
				groupKeyMap.MarshalTLV(enc, tlv.ContextTag(1))
				enc.StartArray(tlv.ContextTag(2))
				_ = enc.EndContainer()
				_ = enc.EndContainer()
			}
			_ = enc.EndContainer()
			enc.PutBool(tlv.ContextTag(3), more)
			enc.PutUint(tlv.ContextTag(0xFF), 12)
			_ = enc.EndContainer()
			body, err := enc.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			return body
		}
		wantFailure := func(what string, op uint8, payload []byte, ok bool) {
			t.Helper()
			if !ok || op != im.OpcodeStatusResponse {
				t.Fatalf("%s answered 0x%02X (ok=%v), want a StatusResponse", what, op, ok)
			}
			if got := decodeStatusResponseCode(t, payload); got != contract.StatusFailure {
				t.Fatalf("%s answered %v, want FAILURE", what, got)
			}
		}
		op, payload, ok := gh.exchangeOn(0x7100, im.OpcodeWriteRequest, write(false, false))
		wantFailure("an empty write", op, payload, ok)

		op, _, ok = gh.exchangeOn(0x7101, im.OpcodeWriteRequest, write(true, true))
		if !ok || op != im.OpcodeWriteResponse {
			t.Fatalf("the first chunk answered 0x%02X (ok=%v), want WriteResponse", op, ok)
		}
		op, payload, ok = gh.exchangeOn(0x7101, im.OpcodeWriteRequest, write(false, false))
		wantFailure("an empty last chunk", op, payload, ok)

		op, payload, ok = gh.exchangeOn(0x7102, im.OpcodeWriteRequest, write(false, true))
		if !ok || op != im.OpcodeWriteResponse {
			t.Fatalf("the next write answered 0x%02X (ok=%v), want WriteResponse", op, ok)
		}
		children := decodeTLVTree(t, payload).mustChild(t, 0).Children
		if len(children) != 1 || children[0].mustChild(t, 1).mustChild(t, 0).El.Uint != uint64(contract.StatusSuccess) {
			t.Fatalf("the next write's statuses %+v, want one SUCCESS: the hold was released", children)
		}
	})
}
