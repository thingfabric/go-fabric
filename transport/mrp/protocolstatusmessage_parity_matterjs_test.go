// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mrp_test

import (
	"bytes"
	"testing"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestStatusReportLayoutParityMatterJS holds the encoder to matter.js
// ProtocolStatusMessage.ts:39-48 at effbe2151: the general code, the
// protocol id with the vendor id shifted into its upper 16 bits, the
// protocol code, all little-endian, then the protocol data.
func TestStatusReportLayoutParityMatterJS(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		r    mrp.StatusReport
		want []byte
	}{
		{
			"secure channel close session",
			mrp.StatusReport{General: mrp.GeneralStatusSuccess, ProtocolID: mrp.SecureChannelProtocolID, Protocol: uint16(mrp.SecureChannelStatusCloseSession)},
			[]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x03, 0x00},
		},
		{
			// The vendor id in the upper 16 bits of the protocol id.
			"vendor shift",
			mrp.StatusReport{General: mrp.GeneralStatusFailure, ProtocolID: 0x0002, VendorID: 0xFFF1, Protocol: 0x0052},
			[]byte{0x01, 0x00, 0x02, 0x00, 0xF1, 0xFF, 0x52, 0x00},
		},
		{
			"protocol data follows",
			mrp.StatusReport{General: mrp.GeneralStatusBusy, Protocol: uint16(mrp.SecureChannelStatusBusy), Data: []byte{0xE8, 0x03}},
			[]byte{0x08, 0x00, 0x00, 0x00, 0x00, 0x00, 0x04, 0x00, 0xE8, 0x03},
		},
		{
			// Empty protocol data is not encoded (ProtocolStatusMessage.ts:44-46).
			"empty protocol data",
			mrp.StatusReport{General: mrp.GeneralStatusFailure, Protocol: uint16(mrp.SecureChannelStatusInvalidParam), Data: []byte{}},
			[]byte{0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, 0x00},
		},
	} {
		if got := c.r.Encode(); !bytes.Equal(got, c.want) {
			t.Errorf("%s: Encode = % X, want % X", c.name, got, c.want)
		}
	}
}

// TestDecodeStatusReportParityMatterJS holds the decoder to matter.js
// ProtocolStatusMessage.ts:50-66 at effbe2151: the protocol id is the low
// 16 bits (:57), the vendor id the high 16 (:58), and the protocol data is
// the rest when there is any, else absent (:55).
func TestDecodeStatusReportParityMatterJS(t *testing.T) {
	t.Parallel()
	r, ok := mrp.DecodeStatusReport([]byte{0x01, 0x00, 0x02, 0x00, 0xF1, 0xFF, 0x52, 0x00})
	if !ok || r.General != mrp.GeneralStatusFailure || r.ProtocolID != 0x0002 || r.VendorID != 0xFFF1 || r.Protocol != 0x0052 || r.Data != nil {
		t.Errorf("decode = %+v, %v", r, ok)
	}
	r, ok = mrp.DecodeStatusReport([]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x04, 0x00, 0xE8, 0x03})
	if !ok || r.Protocol != uint16(mrp.SecureChannelStatusBusy) || !bytes.Equal(r.Data, []byte{0xE8, 0x03}) {
		t.Errorf("decode with data = %+v, %v", r, ok)
	}
	// Shorter than the fixed part: matter.js's DataReader fails the read;
	// the ok=false form is this module's own.
	if _, ok := mrp.DecodeStatusReport(make([]byte, 7)); ok {
		t.Error("a 7-byte body decoded")
	}
}

// TestStatusCodesParityMatterJS holds the code values to matter.js at
// effbe2151: GeneralStatusCode
// (packages/types/src/protocol/definitions/general.ts:7-60) and
// SecureChannelStatusCode (secure-channel.ts:65-84).
func TestStatusCodesParityMatterJS(t *testing.T) {
	t.Parallel()
	general := []mrp.GeneralStatusCode{
		mrp.GeneralStatusSuccess, mrp.GeneralStatusFailure, mrp.GeneralStatusBadPrecondition,
		mrp.GeneralStatusOutOfRange, mrp.GeneralStatusBadRequest, mrp.GeneralStatusUnsupported,
		mrp.GeneralStatusUnexpected, mrp.GeneralStatusResourceExhausted, mrp.GeneralStatusBusy,
		mrp.GeneralStatusTimeout, mrp.GeneralStatusContinue, mrp.GeneralStatusAborted,
		mrp.GeneralStatusInvalidArgument, mrp.GeneralStatusNotFound, mrp.GeneralStatusAlreadyExists,
		mrp.GeneralStatusPermissionDenied, mrp.GeneralStatusDataLoss, mrp.GeneralStatusMessageTooLarge,
	}
	for i, c := range general {
		if int(c) != i {
			t.Errorf("general status %d = %d", i, c)
		}
	}
	for _, c := range []struct {
		got  mrp.SecureChannelStatusCode
		want uint16
		cite string
	}{
		{mrp.SecureChannelStatusSuccess, 0x0000, "secure-channel.ts:67"},
		{mrp.SecureChannelStatusNoSharedTrustRoots, 0x0001, "secure-channel.ts:70"},
		{mrp.SecureChannelStatusInvalidParam, 0x0002, "secure-channel.ts:73"},
		{mrp.SecureChannelStatusCloseSession, 0x0003, "secure-channel.ts:76"},
		{mrp.SecureChannelStatusBusy, 0x0004, "secure-channel.ts:79"},
		{mrp.SecureChannelStatusGeneralError, 0xffff, "secure-channel.ts:84"},
	} {
		if uint16(c.got) != c.want {
			t.Errorf("%s: %#04x, want %#04x", c.cite, uint16(c.got), c.want)
		}
	}
	// SECURE_CHANNEL_PROTOCOL_ID (secure-channel.ts:10).
	if mrp.SecureChannelProtocolID != 0x0000 {
		t.Errorf("SecureChannelProtocolID = %#04x", mrp.SecureChannelProtocolID)
	}
}

// TestHandshakeReplyZeroIsNoReply holds the zero HandshakeReply to "no
// reply": its opcode is 0x00, which no handshake step answers with, and an
// opcode survives the round trip through the protocol header's byte.
func TestHandshakeReplyZeroIsNoReply(t *testing.T) {
	t.Parallel()
	var r mrp.HandshakeReply
	if r.Opcode != 0 || r.Payload != nil {
		t.Errorf("zero HandshakeReply = %+v", r)
	}
	r = mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2, Payload: []byte{1}}
	if mrp.SCOpcode(uint8(r.Opcode)) != mrp.SCOpcodeSigma2 {
		t.Errorf("opcode %#02x, want Sigma2 %#02x", uint8(r.Opcode), mrp.SCOpcodeSigma2)
	}
}
