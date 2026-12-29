// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// constraintFieldsError is a typed reader reject carrying ConstraintError.
type constraintFieldsError struct{}

func (constraintFieldsError) Error() string { return "field out of range" }
func (constraintFieldsError) MatterStatusCode() contract.Status {
	return contract.StatusConstraintError
}

// invokeCountingDispatcher counts the commands that reach Invoke.
type invokeCountingDispatcher struct {
	fakeDispatcher
	invokes int
}

// Version implements [im.Dispatcher].
func (*invokeCountingDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *invokeCountingDispatcher) Invoke(ctx context.Context, subject contract.Subject, p ConcreteCommandPath, f any) InvokeResult {
	d.invokes++
	return d.fakeDispatcher.Invoke(ctx, subject, p, f)
}

// encodeTwoCommandInvoke builds an InvokeRequest with two commands whose
// fields structs each carry one uint field.
func encodeTwoCommandInvoke(t *testing.T) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutBool(tlv.ContextTag(tagInvokeReqSuppressResponse), false)
	enc.PutBool(tlv.ContextTag(tagInvokeReqTimedRequest), false)
	enc.StartArray(tlv.ContextTag(tagInvokeReqInvokeRequests))
	for cmd := uint64(1); cmd <= 2; cmd++ {
		enc.StartStruct(tlv.AnonymousTag())
		enc.StartList(tlv.ContextTag(tagCmdDataPath))
		enc.PutUint(tlv.ContextTag(tagCmdPathEndpoint), 1)
		enc.PutUint(tlv.ContextTag(tagCmdPathCluster), 6)
		enc.PutUint(tlv.ContextTag(tagCmdPathCommand), cmd)
		_ = enc.EndContainer()
		enc.StartStruct(tlv.ContextTag(tagCmdDataFields))
		enc.PutUint(tlv.ContextTag(0), 0x10000)
		enc.PutUint(tlv.ContextTag(1), 7) // a second field the reject must drain past
		_ = enc.EndContainer()
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}
	return wire
}

// TestInvokeRequest_TypedFieldsRejectBecomesPerCommandStatus pins that a
// [CommandFieldsReader] reject carrying a status marks only that command,
// leaves the batch decodable, and makes [HandleInvokeRequest] answer the
// command with the status without invoking it — matter.js
// CommandInvokeResponse.ts:490-493 (validate before invoke) and
// :515-552 (validation failure → CommandStatusIB) at 2fc8945be.
func TestInvokeRequest_TypedFieldsRejectBecomesPerCommandStatus(t *testing.T) {
	t.Parallel()
	reader := func(path CommandPath, dec *tlv.Decoder, _ tlv.Element) (any, error) {
		el, err := dec.Next() // first field only; the rest must be drained by the IM layer
		if err != nil {
			return nil, err
		}
		if path.CommandID() == 1 && el.Uint > 0xFFFF {
			return nil, constraintFieldsError{}
		}
		if err := skipContainer(dec); err != nil {
			return nil, err
		}
		return "decoded", nil
	}
	req, err := UnmarshalInvokeRequestTLV(tlv.NewDecoder(encodeTwoCommandInvoke(t)), reader)
	if err != nil {
		t.Fatalf("UnmarshalInvokeRequestTLV: %v", err)
	}
	if len(req.Invokes) != 2 {
		t.Fatalf("decoded %d invokes, want 2 (the batch must survive one rejected command)", len(req.Invokes))
	}
	if req.Invokes[0].DecodeStatus != contract.StatusConstraintError || req.Invokes[0].Fields != nil {
		t.Errorf("invoke 0: DecodeStatus=%v Fields=%v, want ConstraintError and nil", req.Invokes[0].DecodeStatus, req.Invokes[0].Fields)
	}
	if req.Invokes[1].DecodeStatus != contract.StatusSuccess || req.Invokes[1].Fields != "decoded" {
		t.Errorf("invoke 1: DecodeStatus=%v Fields=%v, want Success and decoded fields", req.Invokes[1].DecodeStatus, req.Invokes[1].Fields)
	}

	d := &invokeCountingDispatcher{}
	resp := HandleInvokeRequest(unchecked(), d, contract.SubjectOf(unchecked()), req)
	if d.invokes != 1 {
		t.Errorf("dispatcher.Invoke called %d times, want 1 (the rejected command must not execute)", d.invokes)
	}
	if len(resp.Responses) != 2 {
		t.Fatalf("%d responses, want 2", len(resp.Responses))
	}
	if !resp.Responses[0].IsStatus || resp.Responses[0].Status.Status != contract.StatusConstraintError {
		t.Errorf("response 0 = %+v, want CommandStatusIB(ConstraintError)", resp.Responses[0])
	}
}

// TestInvokeRequest_UntypedFieldsErrorStillFailsTheRequest is the
// negative control: a reader error without a status is a malformed
// request.
func TestInvokeRequest_UntypedFieldsErrorStillFailsTheRequest(t *testing.T) {
	t.Parallel()
	reader := func(_ CommandPath, _ *tlv.Decoder, _ tlv.Element) (any, error) {
		return nil, errors.New("garbled")
	}
	if _, err := UnmarshalInvokeRequestTLV(tlv.NewDecoder(encodeTwoCommandInvoke(t)), reader); !errors.Is(err, ErrInvalidInvokeRequest) {
		t.Errorf("err = %v, want ErrInvalidInvokeRequest", err)
	}
}

// consumedFieldsError is a typed reject a reader returns after it read the
// fields container's EndContainer (a mandatory field found missing).
type consumedFieldsError struct{}

func (consumedFieldsError) Error() string                     { return "mandatory field missing" }
func (consumedFieldsError) MatterStatusCode() contract.Status { return contract.StatusInvalidCommand }
func (consumedFieldsError) FieldsContainerConsumed() bool     { return true }

var _ FieldsContainerConsumed = consumedFieldsError{}

// TestInvokeRequest_ConsumedContainerRejectIsNotDrainedTwice pins
// FieldsContainerConsumed: a reader that found its reject only at the
// fields container's end has consumed the EndContainer, and draining the
// container again would swallow the rest of the request. Both commands of
// the batch must still decode, each with the reader's status.
func TestInvokeRequest_ConsumedContainerRejectIsNotDrainedTwice(t *testing.T) {
	t.Parallel()
	reader := func(_ CommandPath, dec *tlv.Decoder, _ tlv.Element) (any, error) {
		for {
			el, err := dec.Next()
			if err != nil {
				return nil, err
			}
			if el.IsEndContainer {
				return nil, consumedFieldsError{}
			}
		}
	}
	req, err := UnmarshalInvokeRequestTLV(tlv.NewDecoder(encodeTwoCommandInvoke(t)), reader)
	if err != nil {
		t.Fatalf("UnmarshalInvokeRequestTLV: %v", err)
	}
	if len(req.Invokes) != 2 {
		t.Fatalf("decoded %d invokes, want 2", len(req.Invokes))
	}
	for i, inv := range req.Invokes {
		if inv.DecodeStatus != contract.StatusInvalidCommand || inv.Path.CommandID() != datatype.CommandID(i+1) {
			t.Errorf("invoke %d = %+v, want InvalidCommand on command %d", i, inv, i+1)
		}
	}
}
