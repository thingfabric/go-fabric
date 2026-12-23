// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

// A port of matter.js packages/protocol/test/protocol/ProtocolStatusCodeTest.ts
// at effbe2151: the StatusReport body with and without protocol data, for a
// standard and a vendor-specific protocol, on values of this module's own.
// The matter.js schema's { protocolId, vendorId } are the ProtocolID and
// VendorID of transport/mrp.StatusReport, the one codec the exchange layer
// sends and reads StatusReports with.

import (
	"bytes"
	"encoding/hex"
	"testing"

	"thingfabric.dev/go-fabric/transport/mrp"
)

func TestProtocolStatusCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   mrp.StatusReport
		wire string
	}{
		{
			// GeneralStatusCode.Failure, BDX_PROTOCOL_ID, BdxStatusCode.BadMessageContent.
			name: "Encodes and decodes without protocol data",
			in:   mrp.StatusReport{General: mrp.GeneralStatusFailure, ProtocolID: 0x0002, Protocol: 0x16},
			wire: "0100020000001600",
		},
		{
			name: "Encodes and decodes vendor specific without protocol data",
			in:   mrp.StatusReport{General: mrp.GeneralStatusSuccess, ProtocolID: 0xc3d4, VendorID: 0xfff3, Protocol: 0},
			wire: "0000d4c3f3ff0000",
		},
		{
			name: "Encodes and decodes vendor specific with protocol data",
			in: mrp.StatusReport{
				General: mrp.GeneralStatusFailure, ProtocolID: 0xc3d4, VendorID: 0xfff3, Protocol: 31292,
				Data: []byte{0x91, 0xa2, 0xb3, 0xc4},
			},
			wire: "0100d4c3f3ff3c7a91a2b3c4",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			enc := tc.in.Encode()
			if got := hex.EncodeToString(enc); got != tc.wire {
				t.Errorf("encoded = %s, want %s", got, tc.wire)
			}
			dec, ok := mrp.DecodeStatusReport(enc)
			if !ok {
				t.Fatal("decode failed")
			}
			if dec.General != tc.in.General || dec.ProtocolID != tc.in.ProtocolID || dec.VendorID != tc.in.VendorID ||
				dec.Protocol != tc.in.Protocol || !bytes.Equal(dec.Data, tc.in.Data) {
				t.Errorf("decoded = %+v, want %+v", dec, tc.in)
			}
			if tc.in.Data == nil && dec.Data != nil {
				t.Errorf("protocol data = %X, want none", dec.Data)
			}
		})
	}
}
