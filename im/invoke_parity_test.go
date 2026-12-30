// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

// A port of connectedhomeip src/app/tests/TestCommandInteraction.cpp at 043d5633 —
// selected TEST_F cases from the command-invocation interaction model.
//
// chip's cases drive a CommandSender and a CommandHandlerImpl in process,
// or the handler alone. The cases here hold parts of theirs on
// HandleInvokeRequest and the
// request decoder: status-code routing, CommandRef echo, the timed flag and
// malformed-message rejection. Each says where it asserts less or
// something else.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/tlv"
)

// TestInvokeParity_HandlerEncodeSimpleCommandData mirrors
// chip src/app/tests/TestCommandInteraction.cpp:1450
// (TestCommandHandlerEncodeSimpleCommandData).
//
// Invariant: an InvokeRequest for a command that returns a payload
// (HasResponse=true) produces an InvokeResponseIB carrying the
// CommandDataIB branch (not the CommandStatusIB branch). chip's case checks
// only that the handler made a response message.
func TestInvokeParity_HandlerEncodeSimpleCommandData(t *testing.T) {
	t.Parallel()
	type onOffFields struct{ OnOff bool }
	d := &fakeDispatcher{
		invokeRes:  onOffFields{OnOff: true},
		invokeStat: contract.StatusSuccess,
	}
	req := InvokeRequest{
		Invokes: []CommandInvocation{
			{Path: ConcreteCommandPath{Endpoint: 1, Cluster: 0x0006, Command: 0x00}},
		},
	}
	ir := HandleInvokeRequest(unchecked(), d, contract.SubjectOf(unchecked()), req)
	if len(ir.Responses) != 1 {
		t.Fatalf("responses=%d, want 1", len(ir.Responses))
	}
	ent := ir.Responses[0]
	if ent.IsStatus {
		t.Fatal("expected CommandData branch, got CommandStatus")
	}
	if !ent.HasResponse {
		t.Fatal("HasResponse=false; response payload was lost")
	}
	got, ok := ent.Response.(onOffFields)
	if !ok || !got.OnOff {
		t.Fatalf("response=%+v, want onOffFields{OnOff:true}", ent.Response)
	}
}

// TestInvokeParity_HandlerEncodeSimpleStatusCode mirrors chip
// src/app/tests/TestCommandInteraction.cpp:1527
// (TestCommandHandlerEncodeSimpleStatusCode).
//
// Invariant: a status-only command (dispatcher returns nil response +
// Success) produces a CommandStatusIB(Success) — NOT a CommandDataIB.
// chip's case checks only that the handler made a response message.
func TestInvokeParity_HandlerEncodeSimpleStatusCode(t *testing.T) {
	t.Parallel()
	d := &fakeDispatcher{invokeStat: contract.StatusSuccess} // nil response
	req := InvokeRequest{
		Invokes: []CommandInvocation{
			{Path: ConcreteCommandPath{Endpoint: 1, Cluster: 0x0006, Command: 0x01}},
		},
	}
	ir := HandleInvokeRequest(unchecked(), d, contract.SubjectOf(unchecked()), req)
	if len(ir.Responses) != 1 {
		t.Fatalf("responses=%d, want 1", len(ir.Responses))
	}
	ent := ir.Responses[0]
	if !ent.IsStatus {
		t.Fatal("expected CommandStatusIB branch for status-only success")
	}
	if ent.Status.Status != contract.StatusSuccess {
		t.Fatalf("status=%v, want Success", ent.Status.Status)
	}
}

// TestInvokeParity_HandlerNotExistCommand: a dispatcher that answers
// UnsupportedCommand yields CommandStatusIB(UnsupportedCommand), the status
// matter.js gives a missing command
// (packages/protocol/src/action/server/CommandInvokeResponse.ts:275-277 at
// 2fc8945be, `Status.UnsupportedCommand`). The path is the one of chip
// src/app/tests/TestCommandInteraction.cpp:1579
// (TestCommandHandler_WithOnInvokeReceivedNotExistCommand); chip's case
// expects Status::InvalidAction for the whole message and no response.
func TestInvokeParity_HandlerNotExistCommand(t *testing.T) {
	t.Parallel()
	d := &fakeDispatcher{invokeStat: contract.StatusUnsupportedCommand}
	req := InvokeRequest{
		Invokes: []CommandInvocation{
			{Path: ConcreteCommandPath{
				Endpoint: 0xDE,
				Cluster:  0xADBE,
				Command:  0xEF,
			}},
		},
	}
	ir := HandleInvokeRequest(unchecked(), d, contract.SubjectOf(unchecked()), req)
	if len(ir.Responses) != 1 {
		t.Fatalf("responses=%d, want 1", len(ir.Responses))
	}
	ent := ir.Responses[0]
	if !ent.IsStatus {
		t.Fatal("expected CommandStatusIB for non-existent command")
	}
	if ent.Status.Status != contract.StatusUnsupportedCommand {
		t.Fatalf("status=%v, want UnsupportedCommand", ent.Status.Status)
	}
}

// TestInvokeParity_HandlerEmptyDataMsg_TimedMismatch holds the im part of
// chip src/app/tests/TestCommandInteraction.cpp:1599
// (TestCommandHandler_WithOnInvokeReceivedEmptyDataMsg), which loops over
// all (messageIsTimed, transactionIsTimed) combinations and expects
// TimedRequestMismatch where they differ, Success where they match.
//
// Here the TimedRequest flag survives the decode, and a dispatcher's
// NeedsTimedInteraction reaches the response. The comparison of flag and
// transaction is the bridge's (TestCheckTimedGate_* in bridge).
func TestInvokeParity_HandlerEmptyDataMsg_TimedMismatch(t *testing.T) {
	t.Parallel()
	t.Run("timed_flag_round_trips", func(t *testing.T) {
		t.Parallel()
		// The InvokeRequestMessage is written by hand, without an
		// endpoint in its path. Wire layout per Matter Core Spec §10.7.9:
		//   Structure {
		//     [0] bool SuppressResponse = false
		//     [1] bool TimedRequest     = true
		//     [2] Array InvokeRequests { Structure { [0] List { [1] u32 Cluster, [2] u32 Command } } }
		//   }
		enc := tlv.NewEncoder()
		enc.StartStruct(tlv.AnonymousTag())    // top
		enc.PutBool(tlv.ContextTag(0), false)  // SuppressResponse
		enc.PutBool(tlv.ContextTag(1), true)   // TimedRequest: true
		enc.StartArray(tlv.ContextTag(2))      // InvokeRequests
		enc.StartStruct(tlv.AnonymousTag())    //   CommandDataIB
		enc.StartList(tlv.ContextTag(0))       //     CommandPathIB
		enc.PutUint(tlv.ContextTag(1), 0x0006) //       Cluster
		enc.PutUint(tlv.ContextTag(2), 0x00)   //       Command
		_ = enc.EndContainer()                 //     end CommandPathIB
		_ = enc.EndContainer()                 //   end CommandDataIB
		_ = enc.EndContainer()                 // end InvokeRequests
		_ = enc.EndContainer()                 // end top
		wire, err := enc.Bytes()
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		dec := tlv.NewDecoder(wire)
		out, err := UnmarshalInvokeRequestTLV(dec, nil)
		if err != nil {
			t.Fatalf("UnmarshalInvokeRequestTLV: %v", err)
		}
		if !out.TimedRequest {
			t.Fatal("TimedRequest flag not preserved")
		}
	})
	t.Run("mismatch_surfaces_NeedsTimedInteraction", func(t *testing.T) {
		t.Parallel()
		d := &fakeDispatcher{invokeStat: contract.StatusNeedsTimedInteraction}
		req := InvokeRequest{
			TimedRequest: false, // message says non-timed
			Invokes: []CommandInvocation{
				{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0x00}},
			},
		}
		// Simulate "transaction requires timed" by having the dispatcher
		// return NeedsTimedInteraction.
		ir := HandleInvokeRequest(unchecked(), d, contract.SubjectOf(unchecked()), req)
		if len(ir.Responses) != 1 || !ir.Responses[0].IsStatus {
			t.Fatalf("expected status-only response, got %+v", ir.Responses)
		}
		if ir.Responses[0].Status.Status != contract.StatusNeedsTimedInteraction {
			t.Fatalf("status=%v, want NeedsTimedInteraction", ir.Responses[0].Status.Status)
		}
	})
}

// TestInvokeParity_CommandSender_InvalidMessage: a garbage byte sequence is
// refused by the InvokeRequest decoder. It has no chip counterpart in
// src/app/tests/TestCommandInteraction.cpp: TestCommandInvalidMessage1 (:926)
// sends a CommandSender a StatusResponse with Busy.
func TestInvokeParity_CommandSender_InvalidMessage(t *testing.T) {
	t.Parallel()
	garbage := []byte{0xDE, 0xAD, 0xBE, 0xEF}
	dec := tlv.NewDecoder(garbage)
	_, err := UnmarshalInvokeRequestTLV(dec, nil)
	if err == nil {
		t.Fatal("expected error for malformed TLV, got nil")
	}
}

// TestInvokeParity_CommandSender_ExtendableCallbackBatchCommandRefEcho:
// when CommandRef is present in the InvokeRequest entry, the same
// CommandRef is echoed in the InvokeResponseIB, on the CommandData and on
// the CommandStatus branch, as chip's handler writes it
// (src/app/CommandHandlerImpl.cpp:883-886 `commandData.Ref`,
// src/app/CommandHandlerImpl.cpp:925-928 `commandStatus.Ref`).
func TestInvokeParity_CommandSender_ExtendableCallbackBatchCommandRefEcho(t *testing.T) {
	t.Parallel()
	const ref1 uint16 = 0x0001
	const ref2 uint16 = 0x0002

	// One entry with response payload, one status-only.
	d := &batchDispatcher{
		results: []InvokeResult{
			{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0x01}, Response: struct{ X int }{7}, Status: contract.StatusSuccess},
			{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0x02}, Status: contract.StatusSuccess},
		},
	}
	req := InvokeRequest{
		Invokes: []CommandInvocation{
			{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0x01}, CommandRef: ref1, HasCommandRef: true},
			{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0x02}, CommandRef: ref2, HasCommandRef: true},
		},
	}
	ir := HandleInvokeRequest(unchecked(), d, contract.SubjectOf(unchecked()), req)
	if len(ir.Responses) != 2 {
		t.Fatalf("responses=%d, want 2", len(ir.Responses))
	}
	for i, ent := range ir.Responses {
		if !ent.HasCommandRef {
			t.Errorf("response[%d]: HasCommandRef=false; expected echo", i)
		}
	}
	if ir.Responses[0].CommandRef != ref1 {
		t.Errorf("response[0]: CommandRef=%d, want %d", ir.Responses[0].CommandRef, ref1)
	}
	if ir.Responses[1].CommandRef != ref2 {
		t.Errorf("response[1]: CommandRef=%d, want %d", ir.Responses[1].CommandRef, ref2)
	}
}

// TestInvokeParity_CommandSender_CommandRefAbsent: without a CommandRef on
// the CommandInvocation the response entry has none either. chip's handler
// cases encode their response the same way, with `aRef = NullOptional`
// (src/app/tests/TestCommandInteraction.cpp:908-922,
// ValidateCommandHandlerEncodeInvokeResponseMessage).
func TestInvokeParity_CommandSender_CommandRefAbsent(t *testing.T) {
	// The request carries no CommandRef.
	t.Parallel()
	d := &fakeDispatcher{invokeStat: contract.StatusSuccess}
	req := InvokeRequest{
		Invokes: []CommandInvocation{
			{
				Path: ConcreteCommandPath{
					Endpoint: 1,
					Cluster:  0x0006,
					Command:  0x01,
				},
				// HasCommandRef intentionally false.
			},
		},
	}
	ir := HandleInvokeRequest(unchecked(), d, contract.SubjectOf(unchecked()), req)
	if len(ir.Responses) != 1 {
		t.Fatalf("responses=%d, want 1", len(ir.Responses))
	}
	if ir.Responses[0].HasCommandRef {
		t.Fatal("response must not have HasCommandRef=true when request had no CommandRef")
	}
}

// TestInvokeParity_CommandHandler_FillsUpResponse: several commands in one
// request each produce exactly one response entry. chip's
// TestCommandHandler_CommandHandlerFillsUpResponse
// (src/app/tests/TestCommandInteraction.cpp:1421) is another case: one
// command whose response fills the message.
func TestInvokeParity_CommandHandler_FillsUpResponse(t *testing.T) {
	t.Parallel()
	d := &fakeDispatcher{invokeStat: contract.StatusSuccess}
	req := InvokeRequest{
		Invokes: []CommandInvocation{
			{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0x00}},
			{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0x01}},
			{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0x02}},
		},
	}
	ir := HandleInvokeRequest(unchecked(), d, contract.SubjectOf(unchecked()), req)
	if len(ir.Responses) != 3 {
		t.Fatalf("responses=%d, want 3 (one per invocation)", len(ir.Responses))
	}
}

// --- helpers for invoke_parity_test.go ---

// batchDispatcher returns preconfigured InvokeResults in order.
type batchDispatcher struct {
	testCapabilities

	results []InvokeResult
	idx     int
}

// Version implements [im.Dispatcher].
func (*batchDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (b *batchDispatcher) Read(_ context.Context, subject contract.Subject, p ConcreteAttributePath) []ReadResult {
	return []ReadResult{{Path: p, Status: contract.StatusSuccess}}
}

func (b *batchDispatcher) Write(_ context.Context, subject contract.Subject, p ConcreteAttributePath, _ AttributeValue) []WriteResult {
	return []WriteResult{{Path: p, Status: contract.StatusSuccess}}
}

func (b *batchDispatcher) Invoke(_ context.Context, subject contract.Subject, _ ConcreteCommandPath, _ any) InvokeResult {
	if b.idx >= len(b.results) {
		return InvokeResult{Status: contract.StatusUnsupportedCommand}
	}
	r := b.results[b.idx]
	b.idx++
	return r
}

var _ Dispatcher = (*batchDispatcher)(nil)
