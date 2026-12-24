// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spake2_test

import (
	"bytes"
	"testing"

	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// TestMRPParameters_RetransmitTimeoutsAreUint32OnTheWire — a commissioner
// may advertise an idle interval above 65535 ms (a sleepy device's
// commissioner, or simply a long one). The two timeouts are TlvUInt32 in
// matter.js (idleInterval and activeInterval, PaseMessages.ts:28-33) and
// uint32 on the CASE path of this module; decoded into 16 bits, 100000
// would wrap to 34464 and pace retransmissions to that peer three times
// too fast.
func TestMRPParameters_RetransmitTimeoutsAreUint32OnTheWire(t *testing.T) {
	t.Parallel()
	idle, active, thresh := uint32(100000), uint32(70000), uint16(4000)
	resp := spake2.PBKDFParamResponse{
		InitiatorRandom:    bytes.Repeat([]byte{0x11}, spake2.PBKDFRandomSize),
		ResponderRandom:    bytes.Repeat([]byte{0x22}, spake2.PBKDFRandomSize),
		ResponderSessionID: 9,
		ResponderSessionParams: &sessionparams.Parameters{
			SessionIdleInterval:    idle,
			SessionActiveInterval:  active,
			SessionActiveThreshold: thresh,
		},
	}
	got, err := spake2.DecodePBKDFParamResponse(resp.Marshal())
	if err != nil {
		t.Fatalf("DecodePBKDFParamResponse: %v", err)
	}
	pm := got.ResponderSessionParams
	if pm == nil {
		t.Fatalf("session params did not round-trip: %+v", pm)
	}
	if pm.SessionIdleInterval != idle {
		t.Errorf("idle = %d, want %d", pm.SessionIdleInterval, idle)
	}
	if pm.SessionActiveInterval != active {
		t.Errorf("active = %d, want %d", pm.SessionActiveInterval, active)
	}
}
