// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020 Project CHIP Authors, Apache-2.0.

package im

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// buildReadRequestWithEventFilters builds a minimal ReadRequest TLV that
// contains only an EventFilters array at context tag 2. Each filter is
// encoded as a struct (anon tag inside array) with tag 0=NodeID and tag
// 1=EventMin, matching matter.js
// packages/types/src/protocol/types/TlvEventFilter.ts:16-17.
func buildReadRequestWithEventFilters(t *testing.T, filters []EventMinimumNumber) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.StartArray(tlv.ContextTag(tagReadReqEventFilters))
	for _, f := range filters {
		enc.StartStruct(tlv.AnonymousTag()) // struct inside array → anonymous
		if f.HasNodeID {
			enc.PutUint(tlv.ContextTag(0), uint64(f.NodeID))
		}
		enc.PutUint(tlv.ContextTag(1), uint64(f.EventMin))
		if err := enc.EndContainer(); err != nil {
			t.Fatalf("EndContainer filter struct: %v", err)
		}
	}
	if err := enc.EndContainer(); err != nil {
		t.Fatalf("EndContainer filters array: %v", err)
	}
	enc.PutBool(tlv.ContextTag(tagReadReqFabricFiltered), false) // mandatory
	if err := enc.EndContainer(); err != nil {
		t.Fatalf("EndContainer ReadRequest: %v", err)
	}
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("buildReadRequestWithEventFilters Bytes: %v", err)
	}
	return wire
}

// TestReadEventFilterArray_SingleFilter exercises readEventFilterArray via
// UnmarshalReadRequestTLV's EventFilters path with a single filter that
// carries a NodeID.
//
// The two fields are nodeId and eventMin of matter.js
// packages/types/src/protocol/types/TlvEventFilter.ts:16-17 at 2fc8945be;
// connectedhomeip's ReadHandler::ProcessEventFilters
// (src/app/ReadHandler.cpp:591-610 at 043d5633) reads EventMin alone.
func TestReadEventFilterArray_SingleFilter(t *testing.T) {
	t.Parallel()
	want := EventMinimumNumber{
		NodeID:    0xDEAD,
		HasNodeID: true,
		EventMin:  42,
	}

	wire := buildReadRequestWithEventFilters(t, []EventMinimumNumber{want})
	dec := tlv.NewDecoder(wire)
	req, err := UnmarshalReadRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalReadRequestTLV: %v", err)
	}
	if len(req.EventFilters) != 1 {
		t.Fatalf("EventFilters: got %d, want 1", len(req.EventFilters))
	}
	got := req.EventFilters[0]
	if got != want {
		t.Errorf("EventFilter: got %+v, want %+v", got, want)
	}
}

// TestReadEventFilterArray_NoNodeID exercises the filter path when
// NodeID is absent.
func TestReadEventFilterArray_NoNodeID(t *testing.T) {
	t.Parallel()
	want := EventMinimumNumber{
		HasNodeID: false,
		EventMin:  7,
	}

	wire := buildReadRequestWithEventFilters(t, []EventMinimumNumber{want})
	dec := tlv.NewDecoder(wire)
	req, err := UnmarshalReadRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalReadRequestTLV: %v", err)
	}
	if len(req.EventFilters) != 1 {
		t.Fatalf("EventFilters: got %d, want 1", len(req.EventFilters))
	}
	got := req.EventFilters[0]
	if got != want {
		t.Errorf("EventFilter: got %+v, want %+v", got, want)
	}
}

// TestReadEventFilterArray_MultipleFilters verifies that multiple
// filter entries are all decoded.
func TestReadEventFilterArray_MultipleFilters(t *testing.T) {
	t.Parallel()
	filters := []EventMinimumNumber{
		{EventMin: 1},
		{EventMin: 2},
		{EventMin: 3},
	}
	wire := buildReadRequestWithEventFilters(t, filters)
	dec := tlv.NewDecoder(wire)
	req, err := UnmarshalReadRequestTLV(dec)
	if err != nil {
		t.Fatalf("UnmarshalReadRequestTLV: %v", err)
	}
	if len(req.EventFilters) != 3 {
		t.Fatalf("EventFilters: got %d, want 3", len(req.EventFilters))
	}
}

// eventFilterWireFixture is a ReadRequestMessage carrying a single
// EventFilterIB with eventMin=40, as a peer encodes it. Written out by
// hand so the tag numbers are pinned independently of our own encoder —
// an encoder/decoder pair that shifts both halves together would keep a
// round-trip test green while every real controller's filter is misread.
//
//	15          struct, anonymous            — ReadRequestMessage
//	36 02       array, context tag 2         — EventFilters
//	15          struct, anonymous            — EventFilterIB
//	24 01 28    uint8, context tag 1, 40     — eventMin
//	18 18       end of struct/array
//	28 03       false, context tag 3         — IsFabricFiltered (mandatory)
//	18          end of struct
//
// Tag layout per matter.js
// packages/types/src/protocol/types/TlvEventFilter.ts:16-17
// (`nodeId: TlvOptionalField(0, …)`, `eventMin: TlvField(1, …)`).
var eventFilterWireFixture = []byte{0x15, 0x36, 0x02, 0x15, 0x24, 0x01, 0x28, 0x18, 0x18, 0x28, 0x03, 0x18}

// TestReadEventFilterArray_DecodesPeerWireLayout decodes the literal
// fixture above. With the two tag numbers swapped, EventMin (context tag 1)
// would land in NodeID and stay 0, and a filtered read would answer the
// whole event buffer.
func TestReadEventFilterArray_DecodesPeerWireLayout(t *testing.T) {
	t.Parallel()
	req, err := UnmarshalReadRequestTLV(tlv.NewDecoder(eventFilterWireFixture))
	if err != nil {
		t.Fatalf("UnmarshalReadRequestTLV: %v", err)
	}
	if len(req.EventFilters) != 1 {
		t.Fatalf("EventFilters: got %d, want 1", len(req.EventFilters))
	}
	got := req.EventFilters[0]
	if got.EventMin != 40 {
		t.Errorf("EventMin = %d, want 40 (context tag 1)", got.EventMin)
	}
	if got.HasNodeID {
		t.Errorf("NodeID = %d (HasNodeID=true), want absent — the fixture carries no context tag 0", got.NodeID)
	}
}

// TestNewEventReports_AppliesEventMinFromWire crosses the whole
// seam the tag numbers sit on: a peer-encoded EventFilterIB with
// eventMin=40 must make the read return only records with Number >= 40,
// rather than replaying every buffered event on each reconnect.
func TestNewEventReports_AppliesEventMinFromWire(t *testing.T) {
	t.Parallel()
	req, err := UnmarshalReadRequestTLV(tlv.NewDecoder(eventFilterWireFixture))
	if err != nil {
		t.Fatalf("UnmarshalReadRequestTLV: %v", err)
	}
	// A wildcard event path — the filter, not the path, does the gating.
	req.EventRequests = []ConcreteEventPath{{}}

	log := NewEventLog(versiontest.Profile())
	log.SeedNumber(38)
	for range 4 { // numbers 39, 40, 41, 42
		log.AppendRecord(EventRecord{Priority: EventPriorityInfo, Endpoint: 2, Cluster: 0x0045, EventID: 0x00})
	}

	pase := EventReadAuthorizer{Version: versiontest.Profile(), Subject: contract.Subject{AuthMode: datatype.AuthModePASE}}
	statuses, reports := NewEventReports(context.Background(), pase, log, req.EventRequests, req.EventFilters)
	if len(statuses) != 0 {
		t.Fatalf("statuses: %+v, want none for a wildcard path", statuses)
	}
	if len(reports) != 3 {
		t.Fatalf("reports: got %d, want 3 (numbers 40..42)", len(reports))
	}
	for _, r := range reports {
		if r.Number < 40 {
			t.Errorf("report Number %d is below the requested EventMin 40; the controller already holds it", r.Number)
		}
	}
}

// TestConcreteEventPath_WildcardHelpers covers the IsWildcard* methods.
func TestConcreteEventPath_WildcardHelpers(t *testing.T) {
	t.Parallel()

	wildcard := ConcreteEventPath{} // all Has* = false
	if !wildcard.IsWildcardEndpoint() {
		t.Error("IsWildcardEndpoint should be true when HasEndpoint=false")
	}
	if !wildcard.IsWildcardCluster() {
		t.Error("IsWildcardCluster should be true when HasCluster=false")
	}
	if !wildcard.IsWildcardEvent() {
		t.Error("IsWildcardEvent should be true when HasEvent=false")
	}

	concrete := ConcreteEventPath{
		Endpoint: 1, HasEndpoint: true,
		Cluster: 0x003B, HasCluster: true,
		Event: 0x01, HasEvent: true,
	}
	if concrete.IsWildcardEndpoint() {
		t.Error("IsWildcardEndpoint should be false when HasEndpoint=true")
	}
	if concrete.IsWildcardCluster() {
		t.Error("IsWildcardCluster should be false when HasCluster=true")
	}
	if concrete.IsWildcardEvent() {
		t.Error("IsWildcardEvent should be false when HasEvent=true")
	}
}

// TestEventFiltersOfAnotherTypeRefuseTheRequest: EventFilters sent as
// something other than an array refuses a ReadRequest and a SubscribeRequest,
// as the other arrays of the two do; served as no filter, the client would
// get the events it asked to leave out. matter.js's array decoder refuses
// another type as well (packages/types/src/tlv/TlvArray.ts:80-81 at
// 2fc8945be).
func TestEventFiltersOfAnotherTypeRefuseTheRequest(t *testing.T) {
	t.Parallel()
	for name, put := range map[string]func(*tlv.Encoder, uint8){
		"unsigned integer": func(enc *tlv.Encoder, tag uint8) { enc.PutUint(tlv.ContextTag(tag), 1) },
		"structure": func(enc *tlv.Encoder, tag uint8) {
			enc.StartStruct(tlv.ContextTag(tag))
			enc.PutUint(tlv.ContextTag(1), 7)
			_ = enc.EndContainer()
		},
		"list": func(enc *tlv.Encoder, tag uint8) { enc.StartList(tlv.ContextTag(tag)); _ = enc.EndContainer() },
	} {
		message := func(tag, filtered uint8, before func(*tlv.Encoder)) *tlv.Decoder {
			enc := tlv.NewEncoder()
			enc.StartStruct(tlv.AnonymousTag())
			before(enc)
			put(enc, tag)
			enc.PutBool(tlv.ContextTag(filtered), true)
			_ = enc.EndContainer()
			wire, err := enc.Bytes()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return tlv.NewDecoder(wire)
		}
		if req, err := UnmarshalReadRequestTLV(message(tagReadReqEventFilters, tagReadReqFabricFiltered, func(*tlv.Encoder) {})); !errors.Is(err, ErrInvalidReadRequest) {
			t.Errorf("ReadRequest with EventFilters as %s: %+v, %v; want ErrInvalidReadRequest", name, req, err)
		}
		if req, err := UnmarshalSubscribeRequestTLV(message(tagSubReqEventFilters, tagSubReqFabricFiltered, func(enc *tlv.Encoder) {
			enc.PutBool(tlv.ContextTag(tagSubReqKeepSubscriptions), false)
			enc.PutUint(tlv.ContextTag(tagSubReqMinIntervalFloor), 0)
			enc.PutUint(tlv.ContextTag(tagSubReqMaxIntervalCeiling), 60)
		})); !errors.Is(err, ErrInvalidSubscribeRequest) {
			t.Errorf("SubscribeRequest with EventFilters as %s: %+v, %v; want ErrInvalidSubscribeRequest", name, req, err)
		}
	}
}

// TestReadEventFilterArray_WrongTypeElementRefusesTheRequest: an
// EventFilters element that is not a structure — here a nested Array
// ahead of a well-formed EventFilterIB, and a scalar — refuses the
// request, as matter.js and connectedhomeip do ([errFilterElement]).
func TestReadEventFilterArray_WrongTypeElementRefusesTheRequest(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.StartArray(tlv.ContextTag(tagReadReqEventFilters))
	// An element of another type: a nested Array where an EventFilterIB
	// structure belongs.
	enc.StartArray(tlv.AnonymousTag())
	enc.PutUint(tlv.AnonymousTag(), 1)
	enc.PutUint(tlv.AnonymousTag(), 2)
	if err := enc.EndContainer(); err != nil {
		t.Fatalf("EndContainer nested array: %v", err)
	}
	// A well-formed EventFilterIB right after it.
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(1), 40) // EventMin
	if err := enc.EndContainer(); err != nil {
		t.Fatalf("EndContainer filter struct: %v", err)
	}
	if err := enc.EndContainer(); err != nil {
		t.Fatalf("EndContainer filters array: %v", err)
	}
	enc.PutBool(tlv.ContextTag(tagReadReqFabricFiltered), true)
	if err := enc.EndContainer(); err != nil {
		t.Fatalf("EndContainer ReadRequest: %v", err)
	}
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}

	if req, err := UnmarshalReadRequestTLV(tlv.NewDecoder(wire)); !errors.Is(err, errFilterElement) {
		t.Fatalf("a nested array in EventFilters: %+v, err %v; want errFilterElement", req, err)
	}
	scalar := tlv.NewEncoder()
	scalar.StartStruct(tlv.AnonymousTag())
	scalar.StartArray(tlv.ContextTag(tagReadReqEventFilters))
	scalar.PutUint(tlv.AnonymousTag(), 7)
	_ = scalar.EndContainer()
	scalar.PutBool(tlv.ContextTag(tagReadReqFabricFiltered), true)
	_ = scalar.EndContainer()
	wire, err = scalar.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if req, err := UnmarshalReadRequestTLV(tlv.NewDecoder(wire)); !errors.Is(err, errFilterElement) {
		t.Fatalf("a scalar in EventFilters: %+v, err %v; want errFilterElement", req, err)
	}
}

// TestFilterArraysRefuseAWrongTypeElement: an element of the
// EventFilters or DataVersionFilters array that is not a structure
// refuses the ReadRequest and the SubscribeRequest alike.
func TestFilterArraysRefuseAWrongTypeElement(t *testing.T) {
	t.Parallel()
	wire := func(arrayTag, fabricFilteredTag uint8, maxInterval bool) []byte {
		enc := tlv.NewEncoder()
		enc.StartStruct(tlv.AnonymousTag())
		if maxInterval {
			enc.PutUint(tlv.ContextTag(tagSubReqMinIntervalFloor), 0)
			enc.PutUint(tlv.ContextTag(tagSubReqMaxIntervalCeiling), 10)
		}
		enc.StartArray(tlv.ContextTag(arrayTag))
		enc.PutUint(tlv.AnonymousTag(), 7)
		_ = enc.EndContainer()
		enc.PutBool(tlv.ContextTag(fabricFilteredTag), true)
		_ = enc.EndContainer()
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	read := func(b []byte) error { _, err := UnmarshalReadRequestTLV(tlv.NewDecoder(b)); return err }
	sub := func(b []byte) error { _, err := UnmarshalSubscribeRequestTLV(tlv.NewDecoder(b)); return err }
	for _, c := range []struct {
		name   string
		wire   []byte
		decode func([]byte) error
	}{
		{"ReadRequest EventFilters", wire(tagReadReqEventFilters, tagReadReqFabricFiltered, false), read},
		{"ReadRequest DataVersionFilters", wire(tagReadReqDataVersionFilters, tagReadReqFabricFiltered, false), read},
		{"SubscribeRequest EventFilters", wire(tagSubReqEventFilters, tagSubReqFabricFiltered, true), sub},
		{"SubscribeRequest DataVersionFilters", wire(tagSubReqDataVersionFilters, tagSubReqFabricFiltered, true), sub},
	} {
		if err := c.decode(c.wire); !errors.Is(err, errFilterElement) {
			t.Errorf("%s with a scalar element: err %v, want errFilterElement", c.name, err)
		}
	}
}

// TestNewEventReports_WalksTheLogOnce: a record several paths select — the
// same wildcard repeated, a wildcard and a concrete path — is reported once,
// in the log's order, and the paths beyond the first cost no copy of the
// log. Mirrors matter.js
// packages/protocol/src/action/server/EventReadResponse.ts:335-367 at
// 2fc8945be (#readAllowedEvents: one walk for the registered paths).
func TestNewEventReports_WalksTheLogOnce(t *testing.T) { //nolint:paralleltest // testing.AllocsPerRun counts the process's allocations
	log := NewEventLog(versiontest.Profile())
	for i := range 64 {
		log.AppendRecord(EventRecord{Priority: EventPriorityInfo, Endpoint: datatype.EndpointNumber(i % 4), Cluster: 0x0045, EventID: 0x00})
	}
	pase := EventReadAuthorizer{Version: versiontest.Profile(), Subject: contract.Subject{AuthMode: datatype.AuthModePASE}}
	read := func(paths []ConcreteEventPath) []EventReport {
		_, events := NewEventReports(context.Background(), pase, log, paths, nil)
		return events
	}
	numbers := func(events []EventReport) (out []datatype.EventNumber) {
		for _, ev := range events {
			out = append(out, ev.Number)
		}
		return out
	}

	one := []ConcreteEventPath{{}}
	repeated := slices.Repeat(one, 200)
	mixed := []ConcreteEventPath{
		{HasEndpoint: true, Endpoint: 3},
		{HasEndpoint: true, Endpoint: 1, HasCluster: true, Cluster: 0x0045, HasEvent: true},
		{HasEndpoint: true, Endpoint: 3, HasCluster: true, Cluster: 0x0045},
		{HasEndpoint: true, Endpoint: 0xFFFF},
	}
	if got, want := numbers(read(repeated)), numbers(read(one)); len(want) != 64 || !slices.Equal(got, want) {
		t.Errorf("repeated wildcard read %v, want %v", got, want)
	}
	got := numbers(read(mixed))
	if len(got) != 32 || !slices.IsSorted(got) {
		t.Errorf("overlapping paths read %d events %v, want endpoint 1's and 3's 32 in order", len(got), got)
	}
	single := testing.AllocsPerRun(20, func() { read(one) })
	many := testing.AllocsPerRun(20, func() { read(repeated) })
	if many > single+2 {
		t.Errorf("200 equal paths allocate %.0f times, one path %.0f; want the same", many, single)
	}
}
