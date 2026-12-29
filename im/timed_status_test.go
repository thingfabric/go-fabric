// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestUnmarshalTimedRequestTLV_Basic verifies that a well-formed
// TimedRequestMessage is decoded correctly.
func TestUnmarshalTimedRequestTLV_Basic(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(tagTimedReqTimeout), 5000) // 5 s
	_ = enc.EndContainer()
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}

	dec := tlv.NewDecoder(wire)
	req, err := UnmarshalTimedRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalTimedRequestTLV: %v", err)
	}
	if req.TimeoutMs != 5000 {
		t.Errorf("TimeoutMs = %d, want 5000", req.TimeoutMs)
	}
}

// TestUnmarshalTimedRequestTLV_WithIMRevision verifies that the IM
// revision field (tag 0xFF) does not cause parse failure.
func TestUnmarshalTimedRequestTLV_WithIMRevision(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(tagTimedReqTimeout), 1000)
	enc.PutUint(tlv.ContextTag(tagInteractionModelRevision), 13)
	_ = enc.EndContainer()
	wire, _ := enc.Bytes()

	dec := tlv.NewDecoder(wire)
	req, err := UnmarshalTimedRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalTimedRequestTLV: %v", err)
	}
	if req.TimeoutMs != 1000 {
		t.Errorf("TimeoutMs = %d, want 1000", req.TimeoutMs)
	}
}

// TestStatusResponse_MarshalTLV_Success verifies that StatusResponse encodes
// a struct containing the status code and IM revision.
func TestStatusResponse_MarshalTLV_Success(t *testing.T) {
	t.Parallel()
	sr := StatusResponse{Status: contract.StatusSuccess}
	enc := tlv.NewEncoder()
	sr.MarshalTLV(enc, versiontest.IM())
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}

	dec := tlv.NewDecoder(wire)
	el, err := dec.Next()
	if err != nil || !el.IsContainer || el.Type != tlv.TypeStructure {
		t.Fatalf("expected struct: err=%v el=%+v", err, el)
	}

	// tag 0 = Status, tag 0xFF = IM revision
	var statusTag, revisionTag bool
	for {
		el, err := dec.Next()
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if el.IsEndContainer {
			break
		}
		if el.Tag.Kind != tlv.TagKindContext {
			continue
		}
		switch uint8(el.Tag.Number) { //nolint:gosec // Tag.Number is uint32 but Matter context tags fit in uint8; the conversion is intentional
		case tagStatusResponseStatus:
			statusTag = true
			if contract.Status(el.Uint) != contract.StatusSuccess { //nolint:gosec // contract.Status is a uint8; Matter status codes fit within the range
				t.Errorf("status = 0x%02X, want Success", el.Uint)
			}
		case tagInteractionModelRevision:
			revisionTag = true
		}
	}
	if !statusTag {
		t.Error("tag 0 (Status) missing from StatusResponse")
	}
	if !revisionTag {
		t.Error("tag 0xFF (IM revision) missing from StatusResponse")
	}
}

// TestSubscribeResponse_MarshalTLV verifies that a SubscribeResponse encodes
// as a structure (matter.js TlvSubscribeResponse,
// packages/types/src/protocol/messages/TlvSubscribeResponse.ts).
func TestSubscribeResponse_MarshalTLV(t *testing.T) {
	t.Parallel()
	sr := SubscribeResponse{
		SubscriptionID: 0x12345678,
		MaxInterval:    30,
	}
	enc := tlv.NewEncoder()
	sr.MarshalTLV(enc, versiontest.IM())
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}

	dec := tlv.NewDecoder(wire)
	el, err := dec.Next()
	if err != nil || !el.IsContainer || el.Type != tlv.TypeStructure {
		t.Fatalf("expected struct: err=%v el=%+v", err, el)
	}
}
