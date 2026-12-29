// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Mirrors matter.js packages/protocol/test/interaction/InteractionClientMessengerTest.ts
// at 2fc8945be, its read and subscribe cases :99 and :205, and the
// receiver's side of :170 and :247. The case :299 is not ported (skipped).
//
// The matter.js test operates a real InteractionClientMessenger against
// a mock MessageExchange. Our Go equivalent exercises the same
// request/response message shapes via direct marshal → unmarshal
// round-trips: what the Go encoder writes, the Go decoder reads back. The
// client itself is tested in client/interaction
// (interaction_client_messenger_parity_matterjs_test.go).

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestMessengerParity_ReadRequestFitsPayload mirrors
// InteractionClientMessengerTest.ts:99 (case "reads attributes").
//
// Invariant: a ReadRequest with one attribute path must encode inside
// a single MTU-sized payload (< 1200 bytes). Validates that the
// ReadRequest TLV round-trips without truncation.
func TestMessengerParity_ReadRequestFitsPayload(t *testing.T) {
	t.Parallel()
	// matter.js drops data version filters from a read request larger than
	// exchange.maxPayloadSize
	// (packages/protocol/src/interaction/InteractionMessenger.ts:1205,
	// `encoded.byteLength <= this.exchange.maxPayloadSize`).
	req := ReadRequest{
		AttributeRequests: []ConcreteAttributePath{
			{}, // wildcard — equivalent to matter.js attributeRequests: [{}]
		},
		FabricFiltered: true,
	}
	enc := tlv.NewEncoder()
	req.MarshalTLV(enc, versiontest.IM())
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("MarshalTLV: %v", err)
	}
	const maxPayloadSize = 1200
	if len(wire) >= maxPayloadSize {
		t.Fatalf("ReadRequest wire length %d >= maxPayloadSize %d", len(wire), maxPayloadSize)
	}
	// Decode back.
	dec := tlv.NewDecoder(wire)
	out, err := UnmarshalReadRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalReadRequestTLV: %v", err)
	}
	if !out.FabricFiltered {
		t.Fatal("FabricFiltered round-trip failed")
	}
	if len(out.AttributeRequests) != 1 {
		t.Fatalf("AttributeRequests length=%d, want 1", len(out.AttributeRequests))
	}
}

// TestMessengerParity_ReadRequestWithManyDataVersionFilters: a
// ReadRequestMessage with 70 DataVersionFilter entries decodes whole. The
// matter.js case "reads attributes with too many dataVersionFilters"
// (InteractionClientMessengerTest.ts:170) is the sender's side of it: its
// client drops filters until the request fits a message and sends 68 of
// 70. The TLV is written by hand, so the decoder is not held to this
// module's encoder.
func TestMessengerParity_ReadRequestWithManyDataVersionFilters(t *testing.T) {
	t.Parallel()
	const n = 70
	// Encode a ReadRequestMessage with 70 DataVersionFilter entries.
	// Wire layout per Matter Core Spec §10.7.2:
	//   Structure {
	//     [0] Array AttributeRequests { List {} }  ← one wildcard path
	//     [3] bool FabricFiltered = true
	//     [4] Array DataVersionFilters {
	//         Structure { [0] List { [1] u16 Endpoint, [2] u32 Cluster }, [1] u32 DataVersion }
	//         × 70
	//     }
	//   }
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())  // top ReadRequestMessage
	enc.StartArray(tlv.ContextTag(0))    // AttributeRequests
	enc.StartList(tlv.AnonymousTag())    //   wildcard path (empty list)
	_ = enc.EndContainer()               //   end path
	_ = enc.EndContainer()               // end AttributeRequests
	enc.PutBool(tlv.ContextTag(3), true) // FabricFiltered
	enc.StartArray(tlv.ContextTag(4))    // DataVersionFilters
	for i := range n {
		enc.StartStruct(tlv.AnonymousTag())             // DataVersionFilterIB
		enc.StartList(tlv.ContextTag(0))                //   Path (ClusterPathIB)
		enc.PutUint(tlv.ContextTag(1), uint64(i))       // EndpointID
		enc.PutUint(tlv.ContextTag(2), 0)               // ClusterID=0
		_ = enc.EndContainer()                          //   end Path
		dataVer := 0xFFFFFFFF - uint32(i+1)*1024        //nolint:gosec // test
		enc.PutUint(tlv.ContextTag(1), uint64(dataVer)) // DataVersion
		_ = enc.EndContainer()                          // end DataVersionFilterIB
	}
	_ = enc.EndContainer() // end DataVersionFilters
	_ = enc.EndContainer() // end top
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	dec := tlv.NewDecoder(wire)
	out, err := UnmarshalReadRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalReadRequestTLV: %v", err)
	}
	if len(out.DataVersionFilters) != n {
		t.Fatalf("DataVersionFilters count=%d, want %d", len(out.DataVersionFilters), n)
	}
	// Spot-check last filter.
	last := out.DataVersionFilters[n-1]
	if last.Endpoint != datatype.EndpointNumber(n-1) { //nolint:gosec // test
		t.Fatalf("last filter endpoint=%d, want %d", last.Endpoint, n-1)
	}
}

// TestMessengerParity_SubscribeRequestRoundTrip mirrors
// InteractionClientMessengerTest.ts:205 (case "subscribes attributes").
//
// Validates the SubscribeRequest wire shape: keepSubscriptions, cadence
// fields, and attribute path all survive a marshal → unmarshal cycle.
func TestMessengerParity_SubscribeRequestRoundTrip(t *testing.T) {
	t.Parallel()
	req := SubscribeRequest{
		KeepSubscriptions:  true,
		MinIntervalFloor:   0,
		MaxIntervalCeiling: 1,
		AttributeRequests:  []ConcreteAttributePath{{}},
		FabricFiltered:     true,
	}
	enc := tlv.NewEncoder()
	req.MarshalTLV(enc, versiontest.IM())
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("MarshalTLV: %v", err)
	}
	dec := tlv.NewDecoder(wire)
	out, err := UnmarshalSubscribeRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalSubscribeRequestTLV: %v", err)
	}
	if !out.KeepSubscriptions {
		t.Fatal("KeepSubscriptions round-trip failed")
	}
	if out.MinIntervalFloor != 0 {
		t.Fatalf("MinIntervalFloor=%d, want 0", out.MinIntervalFloor)
	}
	if out.MaxIntervalCeiling != 1 {
		t.Fatalf("MaxIntervalCeiling=%d, want 1", out.MaxIntervalCeiling)
	}
	if len(out.AttributeRequests) != 1 {
		t.Fatalf("AttributeRequests length=%d, want 1", len(out.AttributeRequests))
	}
}

// TestMessengerParity_SubscribeRequestWithManyDataVersionFilters: a
// SubscribeRequestMessage with 70 DataVersionFilter entries decodes whole.
// The matter.js case "subscribes attributes with too many
// dataVersionFilters" (InteractionClientMessengerTest.ts:247) is the
// sender's side of it: its client sends 67 of 70. The TLV is written by
// hand, so the decoder is not held to this module's encoder.
func TestMessengerParity_SubscribeRequestWithManyDataVersionFilters(t *testing.T) {
	t.Parallel()
	const n = 70
	// Build SubscribeRequestMessage with 70 DataVersionFilter entries.
	// Wire layout per Matter Core Spec §10.7.4 (tag 8 = DataVersionFilters):
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())  // top SubscribeRequestMessage
	enc.PutBool(tlv.ContextTag(0), true) // KeepSubscriptions
	enc.PutUint(tlv.ContextTag(1), 0)    // MinIntervalFloor
	enc.PutUint(tlv.ContextTag(2), 1)    // MaxIntervalCeiling
	enc.StartArray(tlv.ContextTag(3))    // AttributeRequests
	enc.StartList(tlv.AnonymousTag())    //   wildcard path
	_ = enc.EndContainer()               //   end path
	_ = enc.EndContainer()               // end AttributeRequests
	enc.PutBool(tlv.ContextTag(7), true) // FabricFiltered
	enc.StartArray(tlv.ContextTag(8))    // DataVersionFilters (tag 8)
	for i := range n {
		enc.StartStruct(tlv.AnonymousTag())             // DataVersionFilterIB
		enc.StartList(tlv.ContextTag(0))                //   Path
		enc.PutUint(tlv.ContextTag(1), uint64(i))       //     EndpointID
		enc.PutUint(tlv.ContextTag(2), 0)               //     ClusterID
		_ = enc.EndContainer()                          //   end Path
		dataVer := 0xFFFFFFFF - uint32(i+1)*1024        //nolint:gosec // test
		enc.PutUint(tlv.ContextTag(1), uint64(dataVer)) // DataVersion
		_ = enc.EndContainer()                          // end DataVersionFilterIB
	}
	_ = enc.EndContainer() // end DataVersionFilters
	_ = enc.EndContainer() // end top
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	dec := tlv.NewDecoder(wire)
	out, err := UnmarshalSubscribeRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalSubscribeRequestTLV: %v", err)
	}
	if len(out.DataVersionFilters) != n {
		t.Fatalf("DataVersionFilters count=%d, want %d", len(out.DataVersionFilters), n)
	}
	// Verify keepSubscriptions and cadence survived.
	if !out.KeepSubscriptions {
		t.Fatal("KeepSubscriptions not preserved")
	}
	if out.MaxIntervalCeiling != 1 {
		t.Fatalf("MaxIntervalCeiling=%d, want 1", out.MaxIntervalCeiling)
	}
}

// TestMessengerParity_SubscribeRequestEventRequestsRoundTrip: a
// SubscribeRequest with one event path keeps it through MarshalTLV and
// UnmarshalSubscribeRequestTLV; the field is matter.js's optional
// eventRequests, tag 4
// (packages/types/src/protocol/messages/TlvSubscribeRequest.ts:33). An event
// path lost here would leave the subscription's EventPaths empty, and
// Manager.OnEventFired would have no subscriber for the event.
func TestMessengerParity_SubscribeRequestEventRequestsRoundTrip(t *testing.T) {
	t.Parallel()
	req := SubscribeRequest{
		KeepSubscriptions:  true,
		MinIntervalFloor:   1,
		MaxIntervalCeiling: 30,
		AttributeRequests:  []ConcreteAttributePath{{}},
		// EventRequests: one Switch-cluster (0x003B) event path.
		EventRequests: []ConcreteEventPath{
			{
				Endpoint:    1,
				HasEndpoint: true,
				Cluster:     0x003B,
				HasCluster:  true,
				// No HasEvent — wildcard: subscribe to all Switch events.
			},
		},
		FabricFiltered: true,
	}
	enc := tlv.NewEncoder()
	req.MarshalTLV(enc, versiontest.IM())
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("MarshalTLV: %v", err)
	}
	dec := tlv.NewDecoder(wire)
	out, err := UnmarshalSubscribeRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalSubscribeRequestTLV: %v", err)
	}
	// EventRequests must survive the round-trip.
	if len(out.EventRequests) != 1 {
		t.Fatalf("EventRequests count=%d, want 1 (event paths lost in decode)", len(out.EventRequests))
	}
	ep := out.EventRequests[0]
	if !ep.HasEndpoint || ep.Endpoint != 1 {
		t.Fatalf("EventRequests[0].Endpoint: has=%v val=%d, want has=true val=1", ep.HasEndpoint, ep.Endpoint)
	}
	if !ep.HasCluster || ep.Cluster != 0x003B {
		t.Fatalf("EventRequests[0].Cluster: has=%v val=0x%04X, want has=true val=0x003B", ep.HasCluster, ep.Cluster)
	}
	if ep.HasEvent {
		t.Fatal("EventRequests[0].HasEvent should be false (wildcard event subscribe)")
	}
}

// TestMessengerParity_ReportDataSuppressResponseFlag stands for
// InteractionClientMessengerTest.ts:299, which is not ported (case "does not
// block report iteration on final status ack and waits on close").
//
// The case is about the order of the StatusResponse and the close of the
// exchange, which nothing in this package decides; the encoding of the two
// flags is held by TestReportDataOmitsEmptyReportArrays.
func TestMessengerParity_ReportDataSuppressResponseFlag(t *testing.T) {
	t.Skip("FixMe: async close/status-ack ordering (Promise-sequencing) has no direct Go equivalent; the encoding of the flags is covered by TestReportDataOmitsEmptyReportArrays")
}
