// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package message

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// TestHeaderRoundTripUnsecured covers the typical
// commissioning frame: unsecured session, the initiator's source node id
// and no destination — an unsecured message carries exactly one of the two
// (matter.js MessageCodec.ts:236-241 at 2fc8945be).
func TestHeaderRoundTripUnsecured(t *testing.T) {
	in := Header{
		SessionID:       0,
		MessageCounter:  0xCAFEBABE,
		SessionType:     SessionUnicast,
		HasSourceNodeID: true,
		SourceNodeID:    0x0102030405060708,
	}
	wire := in.marshal()
	if len(wire) != 16 {
		t.Fatalf("len(wire)=%d, want 16 (8 fixed + 8 src, no dst)", len(wire))
	}
	out, n, err := UnmarshalHeader(wire)
	if err != nil {
		t.Fatalf("Unmarshal err: %v", err)
	}
	if n != 16 {
		t.Errorf("consumed %d bytes, want 16", n)
	}
	out.Raw = nil // decode-only AAD cache; not part of the semantic header
	if !reflect.DeepEqual(out, in) {
		t.Errorf("got %+v, want %+v", out, in)
	}
}

// TestHeaderWithSourceAndDestNodeID covers the unicast secure
// frame shape (8-byte source + 8-byte dest = 24 bytes total).
func TestHeaderWithSourceAndDestNodeID(t *testing.T) {
	in := Header{
		SessionID:       0x1234,
		MessageCounter:  42,
		HasSourceNodeID: true,
		SourceNodeID:    0x0011223344556677,
		DestSize:        DestNodeID,
		DestNodeID:      0x8899AABBCCDDEEFF,
	}
	wire := in.marshal()
	if len(wire) != 8+8+8 {
		t.Fatalf("len(wire)=%d, want 24", len(wire))
	}
	out, n, err := UnmarshalHeader(wire)
	if err != nil {
		t.Fatalf("Unmarshal err: %v", err)
	}
	if n != 24 {
		t.Errorf("consumed %d, want 24", n)
	}
	out.Raw = nil // decode-only AAD cache; not part of the semantic header
	if !reflect.DeepEqual(out, in) {
		t.Errorf("got %+v, want %+v", out, in)
	}
}

// TestHeaderWithGroupDest covers the 16-bit group case on a group
// session (8 + 8 source + 2 = 18 bytes).
func TestHeaderWithGroupDest(t *testing.T) {
	in := Header{
		MessageCounter:  1,
		SessionType:     SessionGroup,
		HasSourceNodeID: true,
		SourceNodeID:    5,
		DestSize:        DestGroup,
		DestGroupID:     0xABCD,
	}
	wire := in.marshal()
	if len(wire) != 18 {
		t.Fatalf("len(wire)=%d, want 18", len(wire))
	}
	out, n, err := UnmarshalHeader(wire)
	if err != nil {
		t.Fatalf("Unmarshal err: %v", err)
	}
	out.Raw = nil // decode-only AAD cache; not part of the semantic header
	if n != 18 || !reflect.DeepEqual(out, in) {
		t.Errorf("decoded %d/%+v want 18/%+v", n, out, in)
	}
}

// TestHeaderSecurityFlagsRoundTrip covers the privacy / extension bits
// and the group session type. The Control bit is exercised separately
// (TestHeaderRejectsControlMessage) because decode rejects it.
func TestHeaderSecurityFlagsRoundTrip(t *testing.T) {
	in := Header{
		MessageCounter:  1,
		SessionType:     SessionGroup,
		HasSourceNodeID: true,
		DestSize:        DestGroup,
		Privacy:         true,
		HasExtension:    true,
	}
	wire := in.marshal()
	out, _, err := UnmarshalHeader(wire)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if out.SessionType != SessionGroup || !out.Privacy || !out.HasExtension {
		t.Fatalf("flags lost: %+v", out)
	}
}

// TestHeaderSecurityFlagsMatchesTheWireByte pins the accessor to the byte
// marshal actually writes at offset 3. That equality is the whole contract:
// a caller feeds the returned byte to the AEAD nonce for a frame whose
// header went out through marshal, so a derivation that drifted from the
// encoder would surface as an authentication failure on the peer rather
// than as anything visible on this side.
func TestHeaderSecurityFlagsMatchesTheWireByte(t *testing.T) {
	for _, h := range []Header{
		{MessageCounter: 1},
		{MessageCounter: 1, SessionType: SessionGroup},
		{MessageCounter: 1, Privacy: true},
		{MessageCounter: 1, Control: true},
		{MessageCounter: 1, HasExtension: true, MessageExtension: []byte{0xAB}},
		{
			MessageCounter: 1, SessionType: SessionGroup, Privacy: true,
			Control: true, HasExtension: true, MessageExtension: []byte{0xAB},
		},
	} {
		if got, want := h.SecurityFlags(), h.marshal()[3]; got != want {
			t.Errorf("%+v: SecurityFlags() = 0x%02X, wire byte 3 = 0x%02X", h, got, want)
		}
	}
}

// TestHeaderSecurityFlagsBits holds the value of each bit, which the
// comparison with the encoder above cannot: both use the same constants.
func TestHeaderSecurityFlagsBits(t *testing.T) {
	for _, tc := range []struct {
		h    Header
		want uint8
	}{
		{Header{}, 0x00},
		{Header{SessionType: SessionGroup}, 0x01},
		{Header{SessionType: 3}, 0x03},
		{Header{HasExtension: true}, 0x20},
		{Header{Control: true}, 0x40},
		{Header{Privacy: true}, 0x80},
	} {
		if got := tc.h.SecurityFlags(); got != tc.want {
			t.Errorf("%+v: SecurityFlags() = 0x%02X, want 0x%02X", tc.h, got, tc.want)
		}
	}
}

// TestHeaderSecurityFlagsAfterDecode — a header that came off the wire
// reports the security-flags byte it was decoded from. Reserved bits 4-2
// are out of scope on purpose: UnmarshalHeader does not retain them, which
// is why [Header.AAD] rather than this accessor is what binds the exact
// received bytes.
func TestHeaderSecurityFlagsAfterDecode(t *testing.T) {
	wire := Header{
		MessageCounter: 1, SessionType: SessionGroup, HasSourceNodeID: true, DestSize: DestGroup,
		Privacy: true, HasExtension: true,
	}.marshal()
	out, _, err := UnmarshalHeader(wire)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got := out.SecurityFlags(); got != wire[3] {
		t.Errorf("SecurityFlags() = 0x%02X, received byte = 0x%02X", got, wire[3])
	}
}

// TestHeaderRejectsControlMessage — the Control (C) security-flag bit is
// rejected on decode. Mirrors matter.js MessageCodec.ts decodeFixedHeader
// ("Control Messages not supported").
func TestHeaderRejectsControlMessage(t *testing.T) {
	wire := Header{MessageCounter: 1}.marshal()
	wire[3] |= 0x40 // Control bit
	_, _, err := UnmarshalHeader(wire)
	if !errors.Is(err, ErrControlMessage) {
		t.Fatalf("err = %v, want ErrControlMessage", err)
	}
}

// TestHeaderRejectsUnsupportedSessionType — a Session Type of 2 or 3
// (reserved) is rejected on decode. Mirrors matter.js MessageCodec.ts
// decodeFixedHeader ("Unsupported session type").
func TestHeaderRejectsUnsupportedSessionType(t *testing.T) {
	for _, st := range []byte{2, 3} {
		wire := Header{MessageCounter: 1}.marshal()
		wire[3] = (wire[3] &^ 0x03) | st
		_, _, err := UnmarshalHeader(wire)
		if !errors.Is(err, ErrUnsupportedSessionType) {
			t.Fatalf("sessionType=%d: err = %v, want ErrUnsupportedSessionType", st, err)
		}
	}
}

// TestHeaderAADIsRawReceivedBytes — after decode, Header.AAD returns the
// exact received header bytes (not a re-encoded copy), mirroring matter.js
// authenticating the raw received header (aad, ExchangeManager.ts:295-296).
func TestHeaderAADIsRawReceivedBytes(t *testing.T) {
	in := Header{
		SessionID:       0x1234,
		MessageCounter:  7,
		HasSourceNodeID: true,
		SourceNodeID:    0x1122334455667788,
	}
	wire := in.marshal()
	out, n, err := UnmarshalHeader(wire)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !bytes.Equal(out.AAD(), wire[:n]) {
		t.Fatalf("AAD = % X, want raw % X", out.AAD(), wire[:n])
	}
	// A header built in memory (Raw nil) falls back to marshal.
	if !bytes.Equal(in.AAD(), in.marshal()) {
		t.Fatalf("in-memory AAD must equal marshal()")
	}
}

// TestHeaderTruncatedFlags rejects a 4-byte buffer (no
// counter).
func TestHeaderTruncatedFlags(t *testing.T) {
	_, _, err := UnmarshalHeader([]byte{0x00, 0x00, 0x00, 0x00})
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
}

// TestHeaderTruncatedSourceNodeID rejects a buffer that flags
// a source but truncates before the 8 source bytes.
func TestHeaderTruncatedSourceNodeID(t *testing.T) {
	in := Header{HasSourceNodeID: true, SourceNodeID: 1}
	wire := in.marshal()
	// Truncate to the first 8 bytes (loses source).
	_, _, err := UnmarshalHeader(wire[:8])
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
}

// TestHeaderRejectsNonZeroVersion catches forward-incompatible
// version bits.
func TestHeaderRejectsNonZeroVersion(t *testing.T) {
	wire := Header{}.marshal()
	wire[0] |= 0x10 // bit 4 of version field
	_, _, err := UnmarshalHeader(wire)
	if !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("err = %v, want ErrUnsupportedVersion", err)
	}
}

// TestHeaderRejectsReservedDestSize catches the 0b11 reserved
// DSIZ encoding.
func TestHeaderRejectsReservedDestSize(t *testing.T) {
	wire := Header{HasSourceNodeID: true, SourceNodeID: 1}.marshal()
	wire[0] |= 0x03 // DSIZ = 0b11 (reserved)
	_, _, err := UnmarshalHeader(wire)
	if !errors.Is(err, ErrReservedDestSize) {
		t.Fatalf("err = %v, want ErrReservedDestSize", err)
	}
}

// --- Protocol Header ---

// TestProtocolHeaderRoundTripMinimum covers the smallest 6-byte form
// (no vendor, no ack).
func TestProtocolHeaderRoundTripMinimum(t *testing.T) {
	in := ProtocolHeader{
		Initiator:  true,
		Opcode:     0x10,
		ExchangeID: 0xABCD,
		ProtocolID: 0x0001,
	}
	wire := in.marshal()
	if len(wire) != 6 {
		t.Fatalf("len(wire)=%d, want 6", len(wire))
	}
	out, n, err := UnmarshalProtocolHeader(wire)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if n != 6 || !reflect.DeepEqual(out, in) {
		t.Errorf("decoded %d/%+v want 6/%+v", n, out, in)
	}
}

// TestProtocolHeaderWithAckRoundTrip covers a reliable response
// carrying both NeedsAck and HasAck.
func TestProtocolHeaderWithAckRoundTrip(t *testing.T) {
	in := ProtocolHeader{
		NeedsAck:   true,
		HasAck:     true,
		Opcode:     0x40,
		ExchangeID: 1,
		ProtocolID: 2,
		AckCounter: 0xDEADBEEF,
	}
	wire := in.marshal()
	if len(wire) != 6+4 {
		t.Fatalf("len(wire)=%d, want 10", len(wire))
	}
	out, _, err := UnmarshalProtocolHeader(wire)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !reflect.DeepEqual(out, in) {
		t.Errorf("got %+v, want %+v", out, in)
	}
}

// vendorProtocolHeaderFixture pins the wire bytes of a V-flagged protocol
// header against the field order of Core Spec §4.4.3: exchange flags,
// protocol opcode, exchange id, vendor id (only when V is set), protocol id.
// A round-trip through encoder and decoder alone cannot see a symmetric
// transposition of the two 16-bit fields, so the fixture is the assertion
// that matters.
var (
	vendorProtocolHeaderFixture = []byte{0x10, 0x05, 0x03, 0x00, 0xF1, 0xFF, 0x04, 0x00}
	vendorProtocolHeaderDecoded = ProtocolHeader{
		Opcode:      0x05,
		ExchangeID:  3,
		ProtocolID:  4,
		HasVendorID: true,
		VendorID:    0xFFF1,
	}
)

// TestProtocolHeaderWithVendorEncodesWireOrder locks the encode side of a
// vendor-specific protocol message against the fixture.
func TestProtocolHeaderWithVendorEncodesWireOrder(t *testing.T) {
	wire := vendorProtocolHeaderDecoded.marshal()
	if !bytes.Equal(wire, vendorProtocolHeaderFixture) {
		t.Fatalf("wire = % X, want % X", wire, vendorProtocolHeaderFixture)
	}
}

// TestProtocolHeaderWithVendorDecodesWireOrder feeds the fixture bytes back
// in: a peer's vendor-qualified header must not surface its vendor id as the
// protocol id, or the bridge routes a vendor payload into the Interaction
// Model dispatcher.
func TestProtocolHeaderWithVendorDecodesWireOrder(t *testing.T) {
	out, n, err := UnmarshalProtocolHeader(vendorProtocolHeaderFixture)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if n != len(vendorProtocolHeaderFixture) {
		t.Errorf("consumed %d bytes, want %d", n, len(vendorProtocolHeaderFixture))
	}
	if !reflect.DeepEqual(out, vendorProtocolHeaderDecoded) {
		t.Errorf("got %+v, want %+v", out, vendorProtocolHeaderDecoded)
	}
}

// TestProtocolHeaderTruncated catches incomplete fixed portion.
func TestProtocolHeaderTruncated(t *testing.T) {
	_, _, err := UnmarshalProtocolHeader([]byte{0x00, 0x00, 0x00})
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
}

// TestProtocolHeaderTruncatedAckCounter catches missing ack-counter
// bytes after the A flag is set.
func TestProtocolHeaderTruncatedAckCounter(t *testing.T) {
	in := ProtocolHeader{HasAck: true, AckCounter: 1, Opcode: 1, ProtocolID: 1}
	wire := in.marshal()
	_, _, err := UnmarshalProtocolHeader(wire[:6]) // chop the ack-counter
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
}

// --- Extensions (Core Spec §4.4.1.7 message / §4.4.3.7 secured) ---

// TestHeaderMessageExtensionRoundTrip locks the message-extension block
// through encode/decode. The block is reserved in Matter 1.x but is part
// of the message header (and thus the AEAD AAD), so it must survive a
// round-trip byte-for-byte.
func TestHeaderMessageExtensionRoundTrip(t *testing.T) {
	in := Header{
		MessageCounter:   7,
		HasSourceNodeID:  true,
		SourceNodeID:     0x0102030405060708,
		HasExtension:     true,
		MessageExtension: []byte{0xDE, 0xAD, 0xBE, 0xEF},
	}
	wire := in.marshal()
	// 8 fixed + 8 source node id + 2 length prefix + 4 data.
	if len(wire) != 8+8+2+4 {
		t.Fatalf("len(wire)=%d, want 22", len(wire))
	}
	out, n, err := UnmarshalHeader(wire)
	if err != nil {
		t.Fatalf("Unmarshal err: %v", err)
	}
	if n != len(wire) {
		t.Errorf("consumed %d, want %d", n, len(wire))
	}
	out.Raw = nil // decode-only AAD cache; not part of the semantic header
	if !reflect.DeepEqual(out, in) {
		t.Errorf("got %+v, want %+v", out, in)
	}
}

// TestHeaderExtensionThenProtocolHeader: when the extension block is
// present, the protocol header is located after it, not at the extension's
// first byte.
func TestHeaderExtensionThenProtocolHeader(t *testing.T) {
	hdr := Header{MessageCounter: 1, HasSourceNodeID: true, SourceNodeID: 1, HasExtension: true, MessageExtension: []byte{0x01, 0x02}}
	proto := ProtocolHeader{Opcode: 0x42, ExchangeID: 0x1234, ProtocolID: 0x0001}
	frame := append(hdr.marshal(), proto.marshal()...)

	out, n, err := UnmarshalHeader(frame)
	if err != nil {
		t.Fatalf("UnmarshalHeader: %v", err)
	}
	if !bytes.Equal(out.MessageExtension, hdr.MessageExtension) {
		t.Fatalf("MessageExtension=%x, want %x", out.MessageExtension, hdr.MessageExtension)
	}
	gotProto, _, err := UnmarshalProtocolHeader(frame[n:])
	if err != nil {
		t.Fatalf("UnmarshalProtocolHeader at offset %d: %v", n, err)
	}
	if gotProto.Opcode != proto.Opcode || gotProto.ExchangeID != proto.ExchangeID {
		t.Errorf("protocol header decoded as %+v, want opcode/exch %#x/%#x — offset slipped past the extension",
			gotProto, proto.Opcode, proto.ExchangeID)
	}
}

// TestHeaderMessageExtensionLengthOverflow rejects a length prefix that
// claims more bytes than the buffer holds — the bounds check mirrored
// from matter.js MessageCodec.ts.
func TestHeaderMessageExtensionLengthOverflow(t *testing.T) {
	in := Header{MessageCounter: 1, HasSourceNodeID: true, SourceNodeID: 1, HasExtension: true, MessageExtension: []byte{0xAA, 0xBB}}
	wire := in.marshal()
	// Inflate the uint16 length prefix (immediately after the 8-byte fixed
	// header and the 8-byte source node id) to exceed the 2 bytes that
	// actually follow it.
	wire[16] = 0xFF
	wire[17] = 0xFF
	_, _, err := UnmarshalHeader(wire)
	if !errors.Is(err, ErrExtensionLength) {
		t.Fatalf("err = %v, want ErrExtensionLength", err)
	}
}

// TestHeaderMessageExtensionTruncatedLength rejects a header whose
// extension flag is set but which ends before the 2-byte length prefix.
func TestHeaderMessageExtensionTruncatedLength(t *testing.T) {
	in := Header{MessageCounter: 1, HasSourceNodeID: true, SourceNodeID: 1, HasExtension: true}
	wire := in.marshal()
	_, _, err := UnmarshalHeader(wire[:16]) // keep fixed header + source node id, drop the length prefix
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
}

// TestProtocolHeaderSecuredExtensionRoundTrip locks the secured-extension
// block through encode/decode.
func TestProtocolHeaderSecuredExtensionRoundTrip(t *testing.T) {
	in := ProtocolHeader{
		Opcode:           0x05,
		ExchangeID:       9,
		ProtocolID:       1,
		HasSecuredExt:    true,
		SecuredExtension: []byte{0x11, 0x22, 0x33},
	}
	wire := in.marshal()
	// 6 fixed + 2 length prefix + 3 data.
	if len(wire) != 6+2+3 {
		t.Fatalf("len(wire)=%d, want 11", len(wire))
	}
	out, n, err := UnmarshalProtocolHeader(wire)
	if err != nil {
		t.Fatalf("Unmarshal err: %v", err)
	}
	if n != len(wire) {
		t.Errorf("consumed %d, want %d", n, len(wire))
	}
	if !reflect.DeepEqual(out, in) {
		t.Errorf("got %+v, want %+v", out, in)
	}
}

// TestProtocolHeaderSecuredExtensionLengthOverflow rejects an inflated
// secured-extension length prefix.
func TestProtocolHeaderSecuredExtensionLengthOverflow(t *testing.T) {
	in := ProtocolHeader{Opcode: 1, ProtocolID: 1, HasSecuredExt: true, SecuredExtension: []byte{0x01}}
	wire := in.marshal()
	// The length prefix sits right after the 6-byte fixed portion.
	wire[6] = 0xFF
	wire[7] = 0xFF
	_, _, err := UnmarshalProtocolHeader(wire)
	if !errors.Is(err, ErrExtensionLength) {
		t.Fatalf("err = %v, want ErrExtensionLength", err)
	}
}

// TestProtocolHeaderTruncatedVendorID catches missing vendor bytes. The
// vendor id sits directly behind the exchange id, so a buffer that stops
// inside it has five bytes.
func TestProtocolHeaderTruncatedVendorID(t *testing.T) {
	in := ProtocolHeader{HasVendorID: true, VendorID: 1, Opcode: 1, ProtocolID: 1}
	wire := in.marshal()
	_, _, err := UnmarshalProtocolHeader(wire[:5])
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
}

// TestProtocolHeaderTruncatedProtocolIDAfterVendor catches a V-flagged
// header whose vendor id is complete but whose protocol id is not: the
// fixed six-byte pre-check is satisfied, yet eight bytes are required.
func TestProtocolHeaderTruncatedProtocolIDAfterVendor(t *testing.T) {
	in := ProtocolHeader{HasVendorID: true, VendorID: 1, Opcode: 1, ProtocolID: 1}
	wire := in.marshal()
	_, _, err := UnmarshalProtocolHeader(wire[:7])
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
}

// TestHeaderTruncatedDestNodeID rejects a buffer that sets DSIZ=DestNodeID but
// has fewer than 8 bytes for the destination: the DestNodeID truncation path
// in UnmarshalHeader.
func TestHeaderTruncatedDestNodeID(t *testing.T) {
	t.Parallel()
	in := Header{DestSize: DestNodeID, DestNodeID: 0x0011223344556677, MessageCounter: 1}
	wire := in.marshal()
	// wire has 8 (base) + 8 (dest) = 16 bytes; truncate to 12 (only 4 dest bytes).
	_, _, err := UnmarshalHeader(wire[:12])
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated (dest node id); got %v", err, err)
	}
}

// TestHeaderTruncatedDestGroup rejects a buffer that sets DSIZ=DestGroup but
// has only 1 byte for the destination group: the DestGroup truncation path
// in UnmarshalHeader.
func TestHeaderTruncatedDestGroup(t *testing.T) {
	t.Parallel()
	in := Header{
		SessionType: SessionGroup, HasSourceNodeID: true, SourceNodeID: 5,
		DestSize: DestGroup, DestGroupID: 0xABCD, MessageCounter: 1,
	}
	wire := in.marshal()
	// wire has 8 (base) + 8 (source) + 2 (dest group) = 18 bytes; truncate
	// to 17 (only 1 dest byte).
	_, _, err := UnmarshalHeader(wire[:17])
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated (dest group); got %v", err, err)
	}
}

// TestProtocolHeaderWithSecuredExt verifies that setting HasSecuredExt=true
// produces a non-zero secured-extension flag in the serialised frame: the
// HasSecuredExt branch of ProtocolHeader's encoder.
func TestProtocolHeaderWithSecuredExt(t *testing.T) {
	t.Parallel()
	in := ProtocolHeader{
		Opcode:        0x01,
		ExchangeID:    10,
		ProtocolID:    0x0001,
		HasSecuredExt: true,
	}
	wire := in.marshal()
	if len(wire) < 1 {
		t.Fatal("empty wire output")
	}
	// The exchange flags byte is wire[0]; bit 3 (exchFlagSecuredExt = 0x08) must be set.
	if wire[0]&0x08 == 0 {
		t.Errorf("wire[0]=0x%02X missing HasSecuredExt flag (bit3)", wire[0])
	}
}

// TestSessionOrderKey: the order key is the session id of a unicast secure
// message and, for an unsecured message, the node id of the handshake's
// initiator — its destination node id when it carries one, else its source
// node id. A group message is of the barrier stream, whatever its session id;
// an unsecured message without a node id, a datagram too short for its header
// and one of a session type no version defines have no key.
func TestSessionOrderKey(t *testing.T) {
	t.Parallel()
	unsecured := func(src, dst *uint64) []byte {
		h := Header{SessionID: 0, MessageCounter: 7}
		if src != nil {
			h.HasSourceNodeID, h.SourceNodeID = true, *src
		}
		if dst != nil {
			h.DestSize, h.DestNodeID = DestNodeID, *dst
		}
		return h.marshal()
	}
	a, b := uint64(0x1122334455667788), uint64(0x0102030405060708)
	keyOf := func(buf []byte) uint32 {
		k, barrier, ok := SessionOrderKey(buf)
		if !ok || barrier {
			t.Fatalf("no stream of its own for % x", buf)
		}
		return k
	}
	for name, tc := range map[string]struct {
		buf     []byte
		key     uint32
		barrier bool
		want    bool
	}{
		"unicast secure":               {[]byte{0x00, 0x34, 0x12, 0x00}, 0x1234, false, true},
		"unsecured, no node id":        {unsecured(nil, nil), 0, false, false},
		"group":                        {[]byte{0x00, 0x34, 0x12, 0x01}, 0, true, true},
		"group, privacy":               {[]byte{0x00, 0x34, 0x12, 0x81}, 0, true, true},
		"group, short":                 {[]byte{0x00, 0x34, 0x12}, 0, false, false},
		"reserved session type":        {[]byte{0x00, 0x34, 0x12, 0x02}, 0, false, false},
		"short":                        {[]byte{0x00, 0x34}, 0, false, false},
		"unsecured, short":             {unsecured(&a, nil)[:10], 0, false, false},
		"unsecured, short destination": {unsecured(&a, &b)[:20], 0, false, false},
	} {
		key, barrier, ok := SessionOrderKey(tc.buf)
		if ok != tc.want || barrier != tc.barrier || (ok && key != tc.key) {
			t.Errorf("%s: (%#x, %v, %v), want (%#x, %v, %v)", name, key, barrier, ok, tc.key, tc.barrier, tc.want)
		}
	}
	request, response := keyOf(unsecured(&a, nil)), keyOf(unsecured(nil, &a))
	if request != response {
		t.Errorf("an initiator's request (source %#x) and the response to it (destination %#x) key %#x and %#x; want one stream", a, a, request, response)
	}
	if request < 1<<16 {
		t.Errorf("unsecured key %#x is in the session ids' range", request)
	}
	if other := keyOf(unsecured(&b, nil)); other == request {
		t.Errorf("initiators %#x and %#x share key %#x", a, b, other)
	}
	if both := keyOf(unsecured(&b, &a)); both != request {
		t.Errorf("a message naming both ids keys %#x, want the destination's %#x", both, request)
	}
}

// TestUnmarshalHeaderEdges holds the decoder at the edges of its bounds:
// a zero-length message extension decodes to a nil block, as a header
// built without one; a header built in memory with a three-byte Raw
// takes its nonce byte from the typed fields; and a truncated protocol
// header names the field it cut — the vendor id of a V-flagged header
// two bytes short of it, the protocol id of a four-byte header.
func TestUnmarshalHeaderEdges(t *testing.T) {
	t.Parallel()
	// flags, session id 1, security flags with the extension bit, counter 1,
	// then a zero-length extension block.
	h, _, err := UnmarshalHeader([]byte{0x00, 0x01, 0x00, secFlagExtensions, 1, 0, 0, 0, 0x00, 0x00})
	if err != nil {
		t.Fatal(err)
	}
	if !h.HasExtension || h.MessageExtension != nil {
		t.Errorf("zero-length extension: HasExtension %v, MessageExtension %#v; want true, nil", h.HasExtension, h.MessageExtension)
	}

	built := Header{SessionType: SessionGroup, Raw: []byte{0x00, 0x00, 0x00}}
	if got, want := built.NonceSecurityFlags(), built.SecurityFlags(); got != want {
		t.Errorf("NonceSecurityFlags with a three-byte Raw = %#x, want the typed %#x", got, want)
	}

	for _, tc := range []struct {
		name string
		buf  []byte
		want string
	}{
		{"four bytes", []byte{0x00, 0x00, 0x01, 0x00}, "protocol id"},
		{"V flag, six bytes", []byte{exchFlagVendor, 0x00, 0x01, 0x00, 0xF1, 0xFF}, "protocol id"},
		{"V flag, five bytes", []byte{exchFlagVendor, 0x00, 0x01, 0x00, 0xF1}, "vendor id"},
	} {
		_, _, err := UnmarshalProtocolHeader(tc.buf)
		if !errors.Is(err, ErrTruncated) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want ErrTruncated naming the %s", tc.name, err, tc.want)
		}
	}
}

// TestCheckFixedHeader: the rules of the first four header bytes, which a
// group receiver applies before any key (groups Decode).
func TestCheckFixedHeader(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		buf  []byte
		want error
	}{
		{"short", []byte{0x06, 0x01, 0x00}, ErrTruncated},
		{"group", []byte{0x06, 0x01, 0x00, 0x01}, nil},
		{"group to a node", []byte{0x05, 0x01, 0x00, 0x01}, ErrGroupSessionHeader},
		{"group without source", []byte{0x02, 0x01, 0x00, 0x01}, ErrGroupSessionHeader},
		{"group control", []byte{0x06, 0x01, 0x00, 0x41}, ErrControlMessage},
		{"version 1", []byte{0x16, 0x01, 0x00, 0x01}, ErrUnsupportedVersion},
	} {
		if err := CheckFixedHeader(tc.buf); !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
			t.Errorf("%s: CheckFixedHeader = %v, want %v", tc.name, err, tc.want)
		}
	}
}
