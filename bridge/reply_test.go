// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package bridge

// White-box tests for the reply-path: defaultAttributeValueWriter,
// defaultCommandFieldsWriter, EncodeReportData, EncodeWriteResponse,
// EncodeInvokeResponse, and (*Bridge).sendReply.
//
// Lives in package bridge (not bridge_test) to access unexported symbols.
// Helpers from receive_test.go (newStartedBridge, wbFakeSessionLookup,
// noopSessionLookup, loopbackSrc) are available because they share the
// same compilation unit.

import (
	"errors"
	"log/slog"
	"math"
	"net"
	"slices"
	"testing"

	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/udp"
)

// ─── helpers ─────────────────────────────────────────────────────────────────

// encodeOne runs defaultAttributeValueWriter with an anonymous tag and returns
// the single decoded TLV element. It fails the test on any encoding or
// decoding error.
func encodeOne(t *testing.T, v im.AttributeValue) tlv.Element {
	t.Helper()
	enc := tlv.NewEncoder()
	if err := defaultAttributeValueWriter(enc, tlv.AnonymousTag(), v); err != nil {
		t.Fatalf("defaultAttributeValueWriter: %v", err)
	}
	b, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encoder.Bytes: %v", err)
	}
	el, err := tlv.NewDecoder(b).Next()
	if err != nil {
		t.Fatalf("decoder.Next: %v", err)
	}
	return el
}

// ─── defaultAttributeValueWriter ─────────────────────────────────────────────

// TestDefaultAttrWriter_NilValue verifies that AttributeValue{Value: nil} is
// encoded as a TLV null element.
func TestDefaultAttrWriter_NilValue(t *testing.T) {
	t.Parallel()
	el := encodeOne(t, im.AttributeValue{IsNull: false, Value: nil})
	if el.Type != tlv.TypeNull || !el.IsNull {
		t.Errorf("want TypeNull/IsNull, got type=0x%02X isNull=%v", el.Type, el.IsNull)
	}
}

// TestDefaultAttrWriter_ExplicitNull verifies that IsNull==true wins over a
// non-nil Value — the encoder must emit null regardless of the Value field.
func TestDefaultAttrWriter_ExplicitNull(t *testing.T) {
	t.Parallel()
	el := encodeOne(t, im.AttributeValue{IsNull: true, Value: true})
	if el.Type != tlv.TypeNull || !el.IsNull {
		t.Errorf("want TypeNull/IsNull when IsNull=true, got type=0x%02X isNull=%v", el.Type, el.IsNull)
	}
}

// TestDefaultAttrWriter_Bool verifies that bool(true) encodes as a TLV boolean
// with Bool==true.
func TestDefaultAttrWriter_Bool(t *testing.T) {
	t.Parallel()
	el := encodeOne(t, im.AttributeValue{Value: true})
	if el.Type != tlv.TypeBoolTrue || !el.Bool {
		t.Errorf("want TypeBoolTrue/Bool=true, got type=0x%02X bool=%v", el.Type, el.Bool)
	}
}

// TestDefaultAttrWriter_Uint8 verifies that uint8(42) encodes as an unsigned
// int TLV element with Uint==42.
func TestDefaultAttrWriter_Uint8(t *testing.T) {
	t.Parallel()
	el := encodeOne(t, im.AttributeValue{Value: uint8(42)})
	if el.Type != tlv.TypeUnsignedInt1 || el.Uint != 42 {
		t.Errorf("want TypeUnsignedInt1/42, got type=0x%02X uint=%d", el.Type, el.Uint)
	}
}

// TestDefaultAttrWriter_Uint16 verifies that uint16(1000) encodes as an
// unsigned int TLV element with Uint==1000.
func TestDefaultAttrWriter_Uint16(t *testing.T) {
	t.Parallel()
	el := encodeOne(t, im.AttributeValue{Value: uint16(1000)})
	if el.Type != tlv.TypeUnsignedInt2 || el.Uint != 1000 {
		t.Errorf("want TypeUnsignedInt2/1000, got type=0x%02X uint=%d", el.Type, el.Uint)
	}
}

// TestDefaultAttrWriter_Uint32 verifies that uint32(70000) encodes as an
// unsigned int TLV element with Uint==70000.
func TestDefaultAttrWriter_Uint32(t *testing.T) {
	t.Parallel()
	el := encodeOne(t, im.AttributeValue{Value: uint32(70000)})
	if el.Type != tlv.TypeUnsignedInt4 || el.Uint != 70000 {
		t.Errorf("want TypeUnsignedInt4/70000, got type=0x%02X uint=%d", el.Type, el.Uint)
	}
}

// TestDefaultAttrWriter_Uint64 verifies that uint64(5_000_000_000) encodes as
// an unsigned int TLV element with Uint==5_000_000_000.
func TestDefaultAttrWriter_Uint64(t *testing.T) {
	t.Parallel()
	const want uint64 = 5_000_000_000
	el := encodeOne(t, im.AttributeValue{Value: want})
	if el.Type != tlv.TypeUnsignedInt8 || el.Uint != want {
		t.Errorf("want TypeUnsignedInt8/%d, got type=0x%02X uint=%d", want, el.Type, el.Uint)
	}
}

// TestDefaultAttrWriter_Int16Negative verifies that int16(-1000) encodes as a
// signed int TLV element with Int==-1000. We pick a value that does NOT fit
// in int8 so the encoder is forced to widen to TypeSignedInt2 — encoder
// auto-narrowing means int16(-100) would land in TypeSignedInt1.
func TestDefaultAttrWriter_Int16Negative(t *testing.T) {
	t.Parallel()
	el := encodeOne(t, im.AttributeValue{Value: int16(-1000)})
	if el.Type != tlv.TypeSignedInt2 || el.Int != -1000 {
		t.Errorf("want TypeSignedInt2/-1000, got type=0x%02X int=%d", el.Type, el.Int)
	}
}

// TestDefaultAttrWriter_Float32 verifies that float32(3.14) encodes as a
// TypeFloat4 element with Float within 1e-5 of 3.14.
func TestDefaultAttrWriter_Float32(t *testing.T) {
	t.Parallel()
	const want = float32(3.14)
	el := encodeOne(t, im.AttributeValue{Value: want})
	if el.Type != tlv.TypeFloat4 {
		t.Errorf("want TypeFloat4, got type=0x%02X", el.Type)
	}
	if math.Abs(el.Float-float64(want)) > 1e-5 {
		t.Errorf("float32 round-trip: want ~%v, got %v", want, el.Float)
	}
}

// TestDefaultAttrWriter_Float64 verifies that float64(2.718281828) encodes as
// a TypeFloat8 element with Float within 1e-5 of the original value.
func TestDefaultAttrWriter_Float64(t *testing.T) {
	t.Parallel()
	const want = float64(2.718281828)
	el := encodeOne(t, im.AttributeValue{Value: want})
	if el.Type != tlv.TypeFloat8 {
		t.Errorf("want TypeFloat8, got type=0x%02X", el.Type)
	}
	if math.Abs(el.Float-want) > 1e-5 {
		t.Errorf("float64 round-trip: want ~%v, got %v", want, el.Float)
	}
}

// TestDefaultAttrWriter_String verifies that "hello" encodes as a UTF-8 string
// TLV element with String=="hello".
func TestDefaultAttrWriter_String(t *testing.T) {
	t.Parallel()
	el := encodeOne(t, im.AttributeValue{Value: "hello"})
	if el.Type != tlv.TypeUTF8Str1 || el.String != "hello" {
		t.Errorf("want TypeUTF8Str1/\"hello\", got type=0x%02X string=%q", el.Type, el.String)
	}
}

// TestDefaultAttrWriter_Octets verifies that []byte{0xDE, 0xAD} encodes as an
// octet-string TLV element whose Octets field matches the input.
func TestDefaultAttrWriter_Octets(t *testing.T) {
	t.Parallel()
	want := []byte{0xDE, 0xAD}
	el := encodeOne(t, im.AttributeValue{Value: want})
	if el.Type != tlv.TypeOctetStr1 {
		t.Errorf("want TypeOctetStr1, got type=0x%02X", el.Type)
	}
	if len(el.Octets) != len(want) || el.Octets[0] != want[0] || el.Octets[1] != want[1] {
		t.Errorf("octets mismatch: want %v, got %v", want, el.Octets)
	}
}

// TestDefaultAttrWriter_UnknownTypeIsUnencodable verifies that an
// unhandled Go type (struct{}{}) is im.ErrUnencodableValue — its path
// answers FAILURE — and no longer degrades to a TLV null element.
func TestDefaultAttrWriter_UnknownTypeIsUnencodable(t *testing.T) {
	t.Parallel()
	err := defaultAttributeValueWriter(tlv.NewEncoder(), tlv.AnonymousTag(), im.AttributeValue{Value: struct{}{}})
	if !errors.Is(err, im.ErrUnencodableValue) {
		t.Errorf("unknown type: %v, want ErrUnencodableValue", err)
	}
}

// ─── defaultCommandFieldsWriter ──────────────────────────────────────────────

// TestDefaultCmdFieldsWriter_EmptyStruct verifies that defaultCommandFieldsWriter
// emits a Structure container followed immediately by an EndContainer — the
// decoder should see TypeStructure (IsContainer) then IsEndContainer.
func TestDefaultCmdFieldsWriter_EmptyStruct(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	defaultCommandFieldsWriter(enc, tlv.AnonymousTag(), nil)
	b, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encoder.Bytes: %v", err)
	}
	dec := tlv.NewDecoder(b)

	first, err := dec.Next()
	if err != nil {
		t.Fatalf("decoder.Next (first): %v", err)
	}
	if first.Type != tlv.TypeStructure || !first.IsContainer {
		t.Errorf("first element: want TypeStructure/IsContainer, got type=0x%02X isContainer=%v", first.Type, first.IsContainer)
	}

	second, err := dec.Next()
	if err != nil {
		t.Fatalf("decoder.Next (second): %v", err)
	}
	if !second.IsEndContainer {
		t.Errorf("second element: want IsEndContainer, got type=0x%02X isEndContainer=%v", second.Type, second.IsEndContainer)
	}
}

// ─── EncodeReportData ─────────────────────────────────────────────────────────

// TestEncodeReportData_Empty verifies that EncodeReportData with an empty
// ReportData returns non-nil bytes of length > 0 that parse as a TLV Structure.
func TestEncodeReportData_Empty(t *testing.T) {
	t.Parallel()
	b, err := EncodeReportData(im.ReportData{})
	if err != nil {
		t.Fatalf("EncodeReportData: unexpected error: %v", err)
	}
	if len(b) == 0 {
		t.Fatal("EncodeReportData: returned zero-length bytes")
	}
	el, err := tlv.NewDecoder(b).Next()
	if err != nil {
		t.Fatalf("decoder.Next: %v", err)
	}
	if el.Type != tlv.TypeStructure {
		t.Errorf("want TypeStructure as root, got type=0x%02X", el.Type)
	}
}

// ─── EncodeWriteResponse ──────────────────────────────────────────────────────

// TestEncodeWriteResponse_Empty verifies that EncodeWriteResponse with an empty
// WriteResponse returns non-nil bytes of length > 0 that parse as a TLV Structure.
func TestEncodeWriteResponse_Empty(t *testing.T) {
	t.Parallel()
	b, err := EncodeWriteResponse(im.WriteResponse{})
	if err != nil {
		t.Fatalf("EncodeWriteResponse: unexpected error: %v", err)
	}
	if len(b) == 0 {
		t.Fatal("EncodeWriteResponse: returned zero-length bytes")
	}
	el, err := tlv.NewDecoder(b).Next()
	if err != nil {
		t.Fatalf("decoder.Next: %v", err)
	}
	if el.Type != tlv.TypeStructure {
		t.Errorf("want TypeStructure as root, got type=0x%02X", el.Type)
	}
}

// ─── EncodeInvokeResponse ─────────────────────────────────────────────────────

// TestEncodeInvokeResponse_Empty verifies that EncodeInvokeResponse with an
// empty InvokeResponse returns non-nil bytes of length > 0 that parse as a TLV
// Structure.
func TestEncodeInvokeResponse_Empty(t *testing.T) {
	t.Parallel()
	b, err := EncodeInvokeResponse(im.InvokeResponse{})
	if err != nil {
		t.Fatalf("EncodeInvokeResponse: unexpected error: %v", err)
	}
	if len(b) == 0 {
		t.Fatal("EncodeInvokeResponse: returned zero-length bytes")
	}
	el, err := tlv.NewDecoder(b).Next()
	if err != nil {
		t.Fatalf("decoder.Next: %v", err)
	}
	if el.Type != tlv.TypeStructure {
		t.Errorf("want TypeStructure as root, got type=0x%02X", el.Type)
	}
}

// ─── (*Bridge).sendReply ─────────────────────────────────────────────────────

// minHeader returns a minimal message.Header and ProtocolHeader for sendReply
// tests. SessionID can be overridden by the caller after construction.
func minHeader(sessionID datatype.SessionID) (*message.Header, message.ProtocolHeader) {
	hdr := &message.Header{
		SessionID:      sessionID,
		MessageCounter: 1,
	}
	proto := message.ProtocolHeader{
		ProtocolID: im.InteractionModelProtocolID,
		Opcode:     im.OpcodeReadRequest,
		ExchangeID: 7,
		Initiator:  true,
	}
	return hdr, proto
}

// TestSendReply_NilSrcReturnsErr verifies that sendReply returns ErrReplySend
// when src is nil, even when the bridge is fully started.
func TestSendReply_NilSrcReturnsErr(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		hdr, proto := minHeader(0)
		err := b.sendReply(inbound{src: nil, hdr: hdr, proto: proto}, im.OpcodeReportData, []byte{0x15, 0x18})
		if !errors.Is(err, ErrReplySend) {
			t.Errorf("want ErrReplySend for nil src, got %v", err)
		}
	})
}

// TestSendReply_UnstartedListenerReturnsErr verifies that sendReply returns
// ErrReplySend when the bridge has no listener (bare struct, never Started).
func TestSendReply_UnstartedListenerReturnsErr(t *testing.T) {
	t.Parallel()
	// Bare bridge — listener is nil (zero value).
	b := &Bridge{
		logger:   slog.Default(),
		sessions: noopSessionLookup{},
	}
	src := udpRoute{&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}}
	hdr, proto := minHeader(0)
	err := b.sendReply(inbound{src: src, hdr: hdr, proto: proto}, im.OpcodeReportData, []byte{0x15, 0x18})
	if !errors.Is(err, ErrReplySend) {
		t.Errorf("want ErrReplySend when listener is nil, got %v", err)
	}
}

// TestSendReply_UnsecuredSucceeds verifies that an unsecured reply (SessionID==0)
// with a valid src sends without error and that unsecuredCounter increments.
//
// macOS routing note: the listener binds on `[::]` (dual-stack wildcard) which
// is NOT a routable destination — sending to `[::]:port` fails with
// `sendto: no route to host`. The test loops the datagram back to the
// listener using its dual-stack-compatible loopback peer (`::1` for v6,
// `127.0.0.1` for v4) at the listener's effective port. The OS accepts
// the datagram even if nothing is reading the receive queue; we only
// assert that the reply path constructs and ships without error.
func TestSendReply_UnsecuredSucceeds(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)

		b.mu.RLock()
		udpAddr := b.listener.LocalAddr()
		b.mu.RUnlock()
		if udpAddr == nil {
			t.Fatal("listener.LocalAddr() returned nil")
		}
		// Map the wildcard-bind to the matching loopback peer. `[::]` listens
		// on both v4 + v6; `::1` is always routable on a running system.
		src := udpRoute{&net.UDPAddr{IP: net.IPv6loopback, Port: udpAddr.Port}}
		if udpAddr.IP.To4() != nil && !udpAddr.IP.IsUnspecified() {
			src.IP = net.IPv4(127, 0, 0, 1)
		}

		hdr, proto := minHeader(0)
		counterBefore := b.unsecuredCounter.Load()

		if err := b.sendReply(inbound{src: src, hdr: hdr, proto: proto}, im.OpcodeReportData, []byte{0x15, 0x18}); err != nil {
			t.Fatalf("sendReply (unsecured): unexpected error: %v", err)
		}

		counterAfter := b.unsecuredCounter.Load()
		if counterAfter <= counterBefore {
			t.Errorf("unsecuredCounter did not increment: before=%d after=%d", counterBefore, counterAfter)
		}
	})
}

// TestSendReply_EncryptedSessionMissingReturnsErr verifies that sendReply returns
// ErrReplySend when the session cannot be found (SessionID!=0, no lookup registered).
func TestSendReply_EncryptedSessionMissingReturnsErr(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t) // uses noopSessionLookup by default → always misses

		src := loopbackSrc()
		hdr, proto := minHeader(42) // non-zero SessionID

		err := b.sendReply(inbound{src: src, hdr: hdr, proto: proto}, im.OpcodeReportData, []byte{0x15, 0x18})
		if !errors.Is(err, ErrReplySend) {
			t.Errorf("want ErrReplySend for unknown session, got %v", err)
		}
	})
}

// ─── chunkReportData ────────────────────────────────────────────────────────

// makeAttributeReport returns one synthetic AttributeReport sized to land
// well above zero on the wire so the chunker has something to budget against.
func makeAttributeReport(endpoint datatype.EndpointNumber) im.AttributeReport {
	return im.AttributeReport{
		Path: im.ConcreteAttributePath{
			Endpoint:    endpoint,
			Cluster:     0x1D,   // Descriptor
			Attribute:   0x0003, // PartsList — value is just a placeholder.
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		},
		Value:       im.AttributeValue{Value: endpoint},
		DataVersion: 1,
	}
}

// TestChunkReportData_SmallSingleChunk verifies the fast path: a small
// ReportData round-trips as one chunk without the chunking flag.
func TestChunkReportData_SmallSingleChunk(t *testing.T) {
	t.Parallel()
	rd := im.ReportData{Reports: []im.AttributeReport{makeAttributeReport(1)}}
	chunks, err := chunkReportData(nil, rd, reportChunkPayloadBudget, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData: %v", err)
	}
	if len(chunks) != 1 {
		t.Fatalf("len(chunks)=%d, want 1", len(chunks))
	}
	if chunks[0].MoreChunkedMessages {
		t.Error("single chunk must not flag MoreChunkedMessages")
	}
}

// TestChunkReportData_BudgetSplits verifies that a ReportData whose
// encoded form exceeds budget is split into multiple chunks, every
// non-terminal chunk carries MoreChunkedMessages=true, and the
// terminal chunk does not.
func TestChunkReportData_BudgetSplits(t *testing.T) {
	t.Parallel()
	reports := make([]im.AttributeReport, 200)
	for i := range reports {
		//nolint:gosec // test fixture, range bounded.
		reports[i] = makeAttributeReport(datatype.EndpointNumber(i + 1))
	}
	rd := im.ReportData{Reports: reports}
	chunks, err := chunkReportData(nil, rd, 200, reportChunkHardCap) // tight budget to force many chunks.
	if err != nil {
		t.Fatalf("chunkReportData: %v", err)
	}
	if len(chunks) < 2 {
		t.Fatalf("expected ≥2 chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		isLast := i == len(chunks)-1
		if isLast && c.MoreChunkedMessages {
			t.Errorf("terminal chunk must not flag MoreChunkedMessages")
		}
		if !isLast && !c.MoreChunkedMessages {
			t.Errorf("chunk %d (non-terminal) missing MoreChunkedMessages flag", i)
		}
	}
	got := 0
	for _, c := range chunks {
		got += len(c.Reports)
	}
	if got != len(reports) {
		t.Errorf("reassembled report count=%d, want %d", got, len(reports))
	}
}

// TestChunkReportData_SuppressResponseRidesLastChunk asserts that a
// SuppressResponse=true on the input lands on the terminal chunk
// only — Matter §10.2.3 requires the receiver to ACK every
// intermediate chunk regardless.
func TestChunkReportData_SuppressResponseRidesLastChunk(t *testing.T) {
	t.Parallel()
	reports := make([]im.AttributeReport, 50)
	for i := range reports {
		//nolint:gosec // test fixture.
		reports[i] = makeAttributeReport(datatype.EndpointNumber(i + 1))
	}
	rd := im.ReportData{Reports: reports, SuppressResponse: true}
	chunks, err := chunkReportData(nil, rd, 200, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData: %v", err)
	}
	if len(chunks) < 2 {
		t.Fatalf("need ≥2 chunks for this test, got %d", len(chunks))
	}
	for i, c := range chunks[:len(chunks)-1] {
		if c.SuppressResponse {
			t.Errorf("chunk %d (non-terminal) leaked SuppressResponse", i)
		}
	}
	if !chunks[len(chunks)-1].SuppressResponse {
		t.Error("terminal chunk lost SuppressResponse")
	}
}

// TestChunkReportData_EmptyInputProducesOneChunk covers the corner
// case where HandleReadRequest returns an empty ReportData — the
// receiver still expects one terminating ReportDataMessage.
func TestChunkReportData_EmptyInputProducesOneChunk(t *testing.T) {
	t.Parallel()
	chunks, err := chunkReportData(nil, im.ReportData{}, reportChunkPayloadBudget, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData: %v", err)
	}
	if len(chunks) != 1 {
		t.Fatalf("len(chunks)=%d, want 1", len(chunks))
	}
	if chunks[0].MoreChunkedMessages {
		t.Error("empty single chunk must not flag MoreChunkedMessages")
	}
}

// makeEventReport returns one synthetic EventReport for testing.
func makeEventReport(endpoint datatype.EndpointNumber) im.EventReport {
	return im.EventReport{
		Path:     im.ConcreteEventPath{Endpoint: endpoint, Cluster: 0x0028, Event: 0x00, HasEndpoint: true, HasCluster: true, HasEvent: true},
		Number:   datatype.EventNumber(endpoint),
		Priority: im.EventPriorityInfo,
	}
}

// TestChunkReportData_EventReports_FastPath verifies that a small
// ReportData with event reports (but no attribute reports) is returned
// as a single chunk.
func TestChunkReportData_EventReports_FastPath(t *testing.T) {
	t.Parallel()
	rd := im.ReportData{
		HasSubscription: true,
		SubscriptionID:  1,
		EventReports:    []im.EventReport{makeEventReport(1)},
	}
	chunks, err := chunkReportData(nil, rd, reportChunkPayloadBudget, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData (event fast path): %v", err)
	}
	if len(chunks) != 1 {
		t.Errorf("len(chunks)=%d, want 1", len(chunks))
	}
}

// TestChunkReportData_EventReports_Splits verifies that event reports
// are chunked when the budget is tight (exercises addEventReport
// closure and its budget-split branch).
func TestChunkReportData_EventReports_Splits(t *testing.T) {
	t.Parallel()
	events := make([]im.EventReport, 100)
	for i := range events {
		events[i] = makeEventReport(datatype.EndpointNumber(i + 1)) //nolint:gosec // test fixture
	}
	rd := im.ReportData{HasSubscription: true, SubscriptionID: 2, EventReports: events}
	chunks, err := chunkReportData(nil, rd, 200, reportChunkHardCap) // tight budget
	if err != nil {
		t.Fatalf("chunkReportData (event splits): %v", err)
	}
	if len(chunks) < 2 {
		t.Fatalf("expected ≥2 chunks, got %d", len(chunks))
	}
	got := 0
	for _, c := range chunks {
		got += len(c.EventReports)
	}
	if got != len(events) {
		t.Errorf("reassembled event count=%d, want %d", got, len(events))
	}
}

// TestChunkReportData_MixedReports_Splits verifies that mixed attribute
// and event reports both flow through the addAttributeReport and
// addEventReport closures with a tight budget.
func TestChunkReportData_MixedReports_Splits(t *testing.T) {
	t.Parallel()
	reports := make([]im.AttributeReport, 20)
	for i := range reports {
		reports[i] = makeAttributeReport(datatype.EndpointNumber(i + 1)) //nolint:gosec // test fixture
	}
	events := make([]im.EventReport, 20)
	for i := range events {
		events[i] = makeEventReport(datatype.EndpointNumber(i + 1)) //nolint:gosec // test fixture
	}
	rd := im.ReportData{Reports: reports, EventReports: events}
	chunks, err := chunkReportData(nil, rd, 200, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData (mixed): %v", err)
	}
	if len(chunks) < 2 {
		t.Fatalf("expected ≥2 chunks for mixed, got %d", len(chunks))
	}
}

// bigPartsList returns a Descriptor.PartsList-shaped AttributeReport
// (Matter §9.5.6.4) whose encoded []uint16 list alone exceeds
// reportChunkHardCap — the shape the finding names: a bridge with
// enough endpoints that a single AttributeReport can never fit any
// datagram, oversized or not.
func bigPartsList(endpoint datatype.EndpointNumber, n int) im.AttributeReport {
	ids := make([]uint16, n)
	for i := range ids {
		ids[i] = uint16(i + 1) //nolint:gosec // test fixture, bounded range.
	}
	return im.AttributeReport{
		Path: im.ConcreteAttributePath{
			Endpoint: endpoint, Cluster: 0x1D, Attribute: 0x0003,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		},
		Value:       im.AttributeValue{Value: ids},
		DataVersion: 1,
	}
}

// bigOctets returns an AttributeReport whose single octet-string value
// alone exceeds reportChunkHardCap: an entry that is no list and so
// cannot be split across chunks.
func bigOctets(endpoint datatype.EndpointNumber, n int) im.AttributeReport {
	return im.AttributeReport{
		Path: im.ConcreteAttributePath{
			Endpoint: endpoint, Cluster: 0x28, Attribute: 0x0001,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		},
		Value:       im.AttributeValue{Value: make([]byte, n)},
		DataVersion: 1,
	}
}

// TestChunkReportData_SplitsOversizedList pins the list chunking matter.js
// chunkAttributePayload and chip's ReportDataEncoder perform: a list too
// large for one chunk travels as a REPLACE-ALL with the leading members
// followed by ListIndex=null appends, every chunk within budget, every
// part at the attribute's DataVersion, the members complete and in order.
func TestChunkReportData_SplitsOversizedList(t *testing.T) {
	t.Parallel()
	rep := bigPartsList(1, 2000)
	rep.DataVersion = 77
	chunks, err := chunkReportData(nil, im.ReportData{Reports: []im.AttributeReport{makeAttributeReport(9), rep}}, reportChunkPayloadBudget, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData: %v", err)
	}
	var got []uint16
	parts := 0
	for ci, c := range chunks {
		body, err := EncodeReportData(c)
		if err != nil {
			t.Fatalf("EncodeReportData: %v", err)
		}
		if len(body) > reportChunkPayloadBudget {
			t.Errorf("chunk %d is %d bytes, budget %d", ci, len(body), reportChunkPayloadBudget)
		}
		for _, r := range c.Reports {
			if r.Path.Endpoint != 1 {
				continue
			}
			if r.IsStatus || r.DataVersion != 77 {
				t.Fatalf("part %d: status=%v dataVersion=%d, want data at 77", parts, r.IsStatus, r.DataVersion)
			}
			var members [][]byte
			switch v := r.Value.Value.(type) {
			case rawListValue:
				if parts != 0 || r.Path.ListAppend {
					t.Fatalf("part %d is a REPLACE-ALL (append=%v); only the first may be", parts, r.Path.ListAppend)
				}
				members = v
			case rawListMember:
				if parts == 0 || !r.Path.ListAppend {
					t.Fatalf("part %d: append=%v, want a ListIndex=null append after the REPLACE-ALL", parts, r.Path.ListAppend)
				}
				members = [][]byte{v}
			default:
				t.Fatalf("part %d carries %T", parts, v)
			}
			for _, m := range members {
				el, err := tlv.NewDecoder(m).Next()
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, uint16(el.Uint)) //nolint:gosec // test fixture ids
			}
			parts++
		}
	}
	if parts < 2 || len(got) != 2000 {
		t.Fatalf("%d parts carried %d members, want the list split and all 2000 members", parts, len(got))
	}
	for i, id := range got {
		if id != uint16(i+1) { //nolint:gosec // bounded
			t.Fatalf("member %d = %d, want %d (order lost)", i, id, i+1)
		}
	}
}

// TestChunkReportData_OversizedSingleAttributeDowngradesToStatus
// verifies that an AttributeReport whose own encoded size breaches
// reportChunkHardCap — and therefore could never be sent as data
// regardless of chunk boundaries, since udp.Listener.Send rejects any
// payload over udp.MaxDatagramSize — is downgraded to an
// AttributeStatusIB(ResourceExhausted) rather than shipped raw and
// refused by the transport.
func TestChunkReportData_OversizedSingleAttributeDowngradesToStatus(t *testing.T) {
	t.Parallel()
	rep := bigOctets(1, 4000) // ~4 KB encoded, well past reportChunkHardCap.
	rd := im.ReportData{Reports: []im.AttributeReport{rep}}

	chunks, err := chunkReportData(nil, rd, reportChunkPayloadBudget, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData: %v", err)
	}
	if len(chunks) != 1 {
		t.Fatalf("len(chunks)=%d, want 1", len(chunks))
	}
	if len(chunks[0].Reports) != 1 {
		t.Fatalf("len(chunks[0].Reports)=%d, want 1", len(chunks[0].Reports))
	}
	got := chunks[0].Reports[0]
	if !got.IsStatus {
		t.Fatal("oversized report was not downgraded to a status entry")
	}
	if got.Status.Status != contract.StatusResourceExhausted {
		t.Errorf("status=%v, want StatusResourceExhausted", got.Status.Status)
	}
	if got.Path != rep.Path {
		t.Errorf("downgraded status entry lost the original path: got %+v, want %+v", got.Path, rep.Path)
	}

	body, err := EncodeReportData(chunks[0])
	if err != nil {
		t.Fatalf("EncodeReportData: %v", err)
	}
	if len(body) > udp.MaxDatagramSize {
		t.Errorf("downgraded chunk still exceeds udp.MaxDatagramSize: %d > %d", len(body), udp.MaxDatagramSize)
	}
}

// TestChunkReportData_OversizedSingleAttributeAmongOthers verifies
// that an oversized entry downgrades to a status without disturbing
// the normal-sized entries around it — chunkReportData must not
// downgrade every report in the batch, only the one that cannot fit
// any datagram on its own.
func TestChunkReportData_OversizedSingleAttributeAmongOthers(t *testing.T) {
	t.Parallel()
	reports := []im.AttributeReport{
		makeAttributeReport(1),
		bigOctets(2, 4000),
		makeAttributeReport(3),
	}
	rd := im.ReportData{Reports: reports}

	chunks, err := chunkReportData(nil, rd, reportChunkPayloadBudget, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData: %v", err)
	}

	var sawStatus, sawEndpoint1, sawEndpoint3 bool
	for _, c := range chunks {
		body, err := EncodeReportData(c)
		if err != nil {
			t.Fatalf("EncodeReportData: %v", err)
		}
		if len(body) > udp.MaxDatagramSize {
			t.Errorf("chunk exceeds udp.MaxDatagramSize: %d > %d", len(body), udp.MaxDatagramSize)
		}
		for _, r := range c.Reports {
			switch {
			case r.IsStatus && r.Path.Endpoint == 2:
				sawStatus = true
				if r.Status.Status != contract.StatusResourceExhausted {
					t.Errorf("status=%v, want StatusResourceExhausted", r.Status.Status)
				}
			case !r.IsStatus && r.Path.Endpoint == 1:
				sawEndpoint1 = true
			case !r.IsStatus && r.Path.Endpoint == 3:
				sawEndpoint3 = true
			}
		}
	}
	if !sawStatus {
		t.Error("oversized entry (endpoint 2) was not downgraded to a status entry")
	}
	if !sawEndpoint1 || !sawEndpoint3 {
		t.Error("normal-sized siblings were dropped or altered alongside the oversized entry")
	}
}

// TestChunkReportData_OversizedSingleEventDowngradesToStatus mirrors
// the attribute-side test for EventReport — the same downgrade must
// apply to an oversized event payload.
func TestChunkReportData_OversizedSingleEventDowngradesToStatus(t *testing.T) {
	t.Parallel()
	ids := make([]uint16, 2000)
	for i := range ids {
		ids[i] = uint16(i + 1) //nolint:gosec // test fixture, bounded range.
	}
	ev := im.EventReport{
		Path:     im.ConcreteEventPath{Endpoint: 1, Cluster: 0x0028, Event: 0x00, HasEndpoint: true, HasCluster: true, HasEvent: true},
		Number:   1,
		Priority: im.EventPriorityInfo,
		Data:     im.AttributeValue{Value: ids},
	}
	rd := im.ReportData{HasSubscription: true, SubscriptionID: 1, EventReports: []im.EventReport{ev}}

	chunks, err := chunkReportData(nil, rd, reportChunkPayloadBudget, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData: %v", err)
	}
	if len(chunks) != 1 || len(chunks[0].EventReports) != 1 {
		t.Fatalf("chunks=%+v, want exactly one chunk with one event report", chunks)
	}
	got := chunks[0].EventReports[0]
	if !got.IsStatus {
		t.Fatal("oversized event report was not downgraded to a status entry")
	}
	if got.Status.Status != contract.StatusResourceExhausted {
		t.Errorf("status=%v, want StatusResourceExhausted", got.Status.Status)
	}

	body, err := EncodeReportData(chunks[0])
	if err != nil {
		t.Fatalf("EncodeReportData: %v", err)
	}
	if len(body) > udp.MaxDatagramSize {
		t.Errorf("downgraded chunk still exceeds udp.MaxDatagramSize: %d > %d", len(body), udp.MaxDatagramSize)
	}
}

// ─── FabricDescriptorStruct TLV encoding ─────────────────────────────────────

// encodeFabricList is a test helper that encodes a
// []opcredsdef.FabricDescriptorStruct via defaultAttributeValueWriter and
// returns the raw TLV bytes.
func encodeFabricList(t *testing.T, fabrics []opcredsdef.FabricDescriptorStruct) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	defaultAttributeValueWriter(enc, tlv.AnonymousTag(), im.AttributeValue{Value: fabrics})
	b, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encoder.Bytes: %v", err)
	}
	return b
}

// TestFabricDescriptorStruct_VidVerificationStatement_TLVOmittedWhenNil
// verifies that the VidVerificationStatement field (tag 0x06) is not present
// in the TLV output when the field is nil.
func TestFabricDescriptorStruct_VidVerificationStatement_TLVOmittedWhenNil(t *testing.T) {
	t.Parallel()
	fabrics := []opcredsdef.FabricDescriptorStruct{
		{
			RootPublicKey: make([]byte, 65),
			VendorId:      0x1234,
			FabricId:      1,
			NodeId:        2,
			Label:         "test",
			FabricIndex:   1,
		},
	}
	raw := encodeFabricList(t, fabrics)
	// Scan for context tag 6 (0x26 = context-tag type 0x26 in compact form,
	// or just check that the raw bytes don't contain 0x26 in a struct context).
	// TLV context tag 6 in a struct field is encoded as byte 0x26 (tag type=2,
	// tag number=6, element type prefix).
	if slices.Contains(raw, 0x26) {
		t.Error("VidVerificationStatement tag 0x06 present in TLV but field is nil")
	}
}

// TestFabricDescriptorStruct_VidVerificationStatement_TLVPresentWhenSet
// verifies that the VidVerificationStatement field (tag 0x06) IS present
// in the TLV output when the field is non-nil.
func TestFabricDescriptorStruct_VidVerificationStatement_TLVPresentWhenSet(t *testing.T) {
	t.Parallel()
	stmt := make([]byte, 10)
	stmt[0] = 0xAB
	fabrics := []opcredsdef.FabricDescriptorStruct{
		{
			RootPublicKey:            make([]byte, 65),
			VendorId:                 0x1234,
			FabricId:                 1,
			NodeId:                   2,
			Label:                    "test",
			VidVerificationStatement: &stmt,
			FabricIndex:              1,
		},
	}
	raw := encodeFabricList(t, fabrics)
	// Verify byte 0xAB appears (the payload content).
	found := slices.Contains(raw, 0xAB)
	if !found {
		t.Error("VidVerificationStatement payload byte 0xAB not found in TLV")
	}
}

// ─── AccessControlExtensionStruct TLV encoding ────────────────────────────────

// TestDefaultAttrWriter_AccessControlExtensionStruct_EmptyList verifies that
// an empty AccessControl.Extension list encodes as a present, empty TLV
// array rather than falling through the type switch's default case to
// TLV null — a null reads as "attribute missing" to a controller, an
// empty array reads as "attribute present, no entries".
func TestDefaultAttrWriter_AccessControlExtensionStruct_EmptyList(t *testing.T) {
	t.Parallel()
	el := encodeOne(t, im.AttributeValue{Value: []acldef.AccessControlExtensionStruct{}})
	if el.Type != tlv.TypeArray || !el.IsContainer {
		t.Fatalf("want TypeArray/IsContainer for empty list, got type=0x%02X isContainer=%v isNull=%v", el.Type, el.IsContainer, el.IsNull)
	}
}

// TestDefaultAttrWriter_AccessControlExtensionStruct_PopulatedList verifies
// that a populated AccessControl.Extension list round-trips its Data
// (context tag 1) and FabricIndex (context tag 254) fields — the shape
// AccessControlExtensionStruct declares in matter.js
// access-control.element.ts. Before the []acldef.AccessControlExtensionStruct
// case existed, the type switch fell through to `default:` and every read
// of this attribute returned TLV null regardless of what was stored.
func TestDefaultAttrWriter_AccessControlExtensionStruct_PopulatedList(t *testing.T) {
	t.Parallel()
	entries := []acldef.AccessControlExtensionStruct{
		{Data: []byte{0xAB, 0xCD, 0xEF}, FabricIndex: 3},
	}
	enc := tlv.NewEncoder()
	defaultAttributeValueWriter(enc, tlv.AnonymousTag(), im.AttributeValue{Value: entries})
	raw, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encoder.Bytes: %v", err)
	}

	dec := tlv.NewDecoder(raw)
	arr, err := dec.Next()
	if err != nil {
		t.Fatalf("decoder.Next (array): %v", err)
	}
	if arr.Type != tlv.TypeArray || !arr.IsContainer {
		t.Fatalf("want TypeArray/IsContainer, got type=0x%02X isContainer=%v", arr.Type, arr.IsContainer)
	}

	entry, err := dec.Next()
	if err != nil {
		t.Fatalf("decoder.Next (entry struct): %v", err)
	}
	if entry.Type != tlv.TypeStructure || !entry.IsContainer {
		t.Fatalf("want TypeStructure/IsContainer for entry, got type=0x%02X isContainer=%v", entry.Type, entry.IsContainer)
	}

	data, err := dec.Next()
	if err != nil {
		t.Fatalf("decoder.Next (Data field): %v", err)
	}
	if data.Tag.Kind != tlv.TagKindContext || data.Tag.Number != 1 {
		t.Errorf("Data field tag=%+v, want context tag 1", data.Tag)
	}
	if !slices.Equal(data.Octets, entries[0].Data) {
		t.Errorf("Data field bytes=%v, want %v", data.Octets, entries[0].Data)
	}

	fabricIdx, err := dec.Next()
	if err != nil {
		t.Fatalf("decoder.Next (FabricIndex field): %v", err)
	}
	if fabricIdx.Tag.Kind != tlv.TagKindContext || fabricIdx.Tag.Number != 254 {
		t.Errorf("FabricIndex field tag=%+v, want context tag 254", fabricIdx.Tag)
	}
	if fabricIdx.Uint != uint64(entries[0].FabricIndex) {
		t.Errorf("FabricIndex=%d, want %d", fabricIdx.Uint, entries[0].FabricIndex)
	}
}

// TestChunkReportData_OversizedListEntryFailsTheAttribute: a list whose one
// entry cannot fit any message is answered with one status on the
// attribute's path — no REPLACE-ALL head, no status on a list-item path,
// which connectedhomeip's Python controller aborts on
// (matter/clusters/attribute.cpp:110-116 at 043d5633, TC-TLSCERT-2.9).
func TestChunkReportData_OversizedListEntryFailsTheAttribute(t *testing.T) {
	t.Parallel()
	small := []byte("small")
	huge := make([]byte, 3000)
	rep := im.AttributeReport{
		Path: im.ConcreteAttributePath{
			Endpoint: 0, Cluster: 0x0801, Attribute: 0x0003,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		},
		Value:       im.AttributeValue{Value: [][]byte{small, small, huge}},
		DataVersion: 3,
	}
	chunks, err := chunkReportData(nil, im.ReportData{Reports: []im.AttributeReport{rep}}, reportChunkPayloadBudget, reportChunkHardCap)
	if err != nil {
		t.Fatalf("chunkReportData: %v", err)
	}
	var reports []im.AttributeReport
	for _, c := range chunks {
		reports = append(reports, c.Reports...)
	}
	if len(reports) != 1 {
		t.Fatalf("%d reports, want one status for the attribute: %+v", len(reports), reports)
	}
	got := reports[0]
	if !got.IsStatus || got.Status.Status != contract.StatusResourceExhausted {
		t.Fatalf("report %+v, want RESOURCE_EXHAUSTED", got)
	}
	if got.Path.ListAppend || got.Path.HasListIndex || got.Path.Attribute != 0x0003 {
		t.Fatalf("status path %+v, want the attribute's path without a list index", got.Path)
	}
}

// TestSecureReplyCarriesNoDestNodeID holds the node ids of a unicast
// reply's header: a reply on a secure session carries none, whatever the
// request carried; on the unsecured session it carries exactly one — the
// peer's source as the destination, or, when the peer named only a
// destination, that as the source.
func TestSecureReplyCarriesNoDestNodeID(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name              string
		req               message.Header
		wantDest, wantSrc bool
		destNode, srcNode uint64
	}{
		{"secure, source named", message.Header{SessionID: 7, HasSourceNodeID: true, SourceNodeID: 0x11}, false, false, 0, 0},
		{"secure, destination named", message.Header{SessionID: 7, DestSize: message.DestNodeID, DestNodeID: 0x22}, false, false, 0, 0},
		{"unsecured, source named", message.Header{HasSourceNodeID: true, SourceNodeID: 0x11}, true, false, 0x11, 0},
		{"unsecured, destination named", message.Header{DestSize: message.DestNodeID, DestNodeID: 0x22}, false, true, 0, 0x22},
		{"unsecured, neither", message.Header{}, false, false, 0, 0},
	} {
		got := unicastReplyHeader(&c.req)
		if hasDest := got.DestSize == message.DestNodeID; hasDest != c.wantDest || (hasDest && got.DestNodeID != c.destNode) {
			t.Errorf("%s: destination %v %#x, want %v %#x", c.name, hasDest, got.DestNodeID, c.wantDest, c.destNode)
		}
		if got.HasSourceNodeID != c.wantSrc || (c.wantSrc && got.SourceNodeID != c.srcNode) {
			t.Errorf("%s: source %v %#x, want %v %#x", c.name, got.HasSourceNodeID, got.SourceNodeID, c.wantSrc, c.srcNode)
		}
	}
}
