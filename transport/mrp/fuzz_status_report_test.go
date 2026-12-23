// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mrp_test

import (
	"bytes"
	"testing"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// FuzzDecodeStatusReport feeds DecodeStatusReport the StatusReport bodies
// a peer sends. Invariant: it never panics, ok holds exactly when the body
// has the 8-byte fixed part, and a decoded report encodes back to the
// bytes it came from — no field is lost or invented.
func FuzzDecodeStatusReport(f *testing.F) {
	f.Add(mrp.StatusReport{General: mrp.GeneralStatusFailure, Protocol: uint16(mrp.SecureChannelStatusInvalidParam)}.Encode())
	f.Add(mrp.StatusReport{ProtocolID: 0x0001, VendorID: 0xFFF1, Data: []byte{1, 2, 3}}.Encode())
	f.Add([]byte{})
	f.Add(make([]byte, 7))
	f.Fuzz(func(t *testing.T, body []byte) {
		r, ok := mrp.DecodeStatusReport(body)
		if ok != (len(body) >= 8) {
			t.Fatalf("DecodeStatusReport(%d bytes) ok = %v", len(body), ok)
		}
		if !ok {
			return
		}
		if got := r.Encode(); !bytes.Equal(got, body) {
			t.Fatalf("re-encoded %x, want %x", got, body)
		}
	})
}
