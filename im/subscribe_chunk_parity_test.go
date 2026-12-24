// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/tlv"
)

// TestParity_Subscribe_InitialDecode_ChunkBoundary verifies that
// UnmarshalSubscribeRequestTLV correctly decodes a SubscribeRequest
// containing multiple AttributeRequests in a single TLV payload: a decoder
// that stopped early in the array would lose paths, and the initial report
// would be incomplete. The array is matter.js's attributeRequests
// (packages/types/src/protocol/messages/TlvSubscribeRequest.ts:30).
func TestParity_Subscribe_InitialDecode_ChunkBoundary(t *testing.T) {
	t.Parallel()

	// Build a SubscribeRequest with three AttributeRequests: the clusters
	// 0x0006, 0x0008 and 0x0201 on endpoint 1.
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutBool(tlv.ContextTag(tagSubReqKeepSubscriptions), false)
	enc.PutUint(tlv.ContextTag(tagSubReqMinIntervalFloor), 1)
	enc.PutUint(tlv.ContextTag(tagSubReqMaxIntervalCeiling), 60)

	// AttributeRequests array (context tag 3) — three paths.
	enc.StartArray(tlv.ContextTag(tagSubReqAttributeRequests))
	for _, clusterID := range []uint32{0x0006, 0x0008, 0x0201} {
		// AttributePathIB is encoded as a List (0x17), not a Struct
		// (Matter Core Spec §10.6.2; matter.js TlvAttributePath,
		// packages/types/src/protocol/types/TlvAttributePath.ts:19).
		enc.StartList(tlv.AnonymousTag())
		enc.PutUint(tlv.ContextTag(2), 1)                 // EndpointID
		enc.PutUint(tlv.ContextTag(3), uint64(clusterID)) // ClusterID
		if err := enc.EndContainer(); err != nil {
			t.Fatalf("EndContainer path: %v", err)
		}
	}
	if err := enc.EndContainer(); err != nil {
		t.Fatalf("EndContainer array: %v", err)
	}

	enc.PutBool(tlv.ContextTag(tagSubReqFabricFiltered), true)
	if err := enc.EndContainer(); err != nil {
		t.Fatalf("EndContainer struct: %v", err)
	}
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}

	dec := tlv.NewDecoder(wire)
	req, err := UnmarshalSubscribeRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalSubscribeRequestTLV: %v", err)
	}
	if got := len(req.AttributeRequests); got != 3 {
		t.Errorf("AttributeRequests len = %d, want 3 (the decode must not drop paths)", got)
	}
	if !req.FabricFiltered {
		t.Error("FabricFiltered = false, want true")
	}
}
