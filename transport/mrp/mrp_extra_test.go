// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mrp_test

import (
	"encoding/binary"
	"testing"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestNewCounterRandomSeed verifies that NewCounter (crypto/rand seeded)
// returns a non-error result and the counter value is accessible.
func TestNewCounterRandomSeed(t *testing.T) {
	t.Parallel()

	c, err := mrp.NewCounter()
	if err != nil {
		t.Fatalf("NewCounter: %v", err)
	}
	// Peek should return the seed (random but non-zero with extremely high probability).
	peek := c.Peek()
	_ = peek // just verify no panic
}

// TestEncodeStatusReportMinimalPayload verifies the 8-byte header
// layout of a StatusReport without protocol data: the Secure Channel
// success report after a session establishment.
func TestEncodeStatusReportMinimalPayload(t *testing.T) {
	t.Parallel()

	out := mrp.StatusReport{
		General:    mrp.GeneralStatusSuccess,
		ProtocolID: mrp.SecureChannelProtocolID,
		Protocol:   uint16(mrp.SecureChannelStatusSuccess),
	}.Encode()
	if len(out) != 8 {
		t.Fatalf("len=%d, want 8", len(out))
	}
	if got := binary.LittleEndian.Uint16(out[0:2]); got != uint16(mrp.GeneralStatusSuccess) {
		t.Errorf("generalCode=%04X, want %04X", got, uint16(mrp.GeneralStatusSuccess))
	}
	if got := binary.LittleEndian.Uint32(out[2:6]); got != uint32(mrp.SecureChannelProtocolID) {
		t.Errorf("protocolID=%08X, want %08X", got, uint32(mrp.SecureChannelProtocolID))
	}
	if got := binary.LittleEndian.Uint16(out[6:8]); got != uint16(mrp.SecureChannelStatusSuccess) {
		t.Errorf("protocolCode=%04X", got)
	}
}

// TestEncodeStatusReportWithPayload verifies that the protocol data is
// appended after the 8-byte header, and that a vendor id lands in the
// upper 16 bits of the protocol id word.
func TestEncodeStatusReportWithPayload(t *testing.T) {
	t.Parallel()

	payload := []byte{0xAA, 0xBB, 0xCC}
	out := mrp.StatusReport{
		General:  mrp.GeneralStatusFailure,
		VendorID: 0x0001,
		Protocol: uint16(mrp.SecureChannelStatusNoSharedTrustRoots),
		Data:     payload,
	}.Encode()
	if len(out) != 8+len(payload) {
		t.Fatalf("len=%d, want %d", len(out), 8+len(payload))
	}
	if got := binary.LittleEndian.Uint32(out[2:6]); got != 0x0001_0000 {
		t.Errorf("protocolID word=%08X, want 00010000", got)
	}
	for i, b := range payload {
		if out[8+i] != b {
			t.Errorf("payload[%d]=%02X, want %02X", i, out[8+i], b)
		}
	}
}

// TestAckTrackerNewAckTrackerNegativeDelay verifies the guard inside
// NewAckTracker that clamps negative delays to 0.
func TestAckTrackerNewAckTrackerNegativeDelay(t *testing.T) {
	t.Parallel()

	// Negative delay should be treated as 0 (no grace period).
	tracker := mrp.NewAckTracker(-1)
	if tracker == nil {
		t.Fatal("NewAckTracker(-1) returned nil")
	}
	// Verify it behaves as a 0-delay tracker: obligation is immediately due.
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 1, Initiator: true}, 100, t0)
	due := tracker.Due(t0)
	if len(due) != 1 {
		t.Fatalf("Due at t0 with 0-delay: len=%d, want 1", len(due))
	}
}

// TestDischargeReturnsTheCounter verifies that Discharge returns
// (counter, true) for a present obligation and clears it atomically.
func TestDischargeReturnsTheCounter(t *testing.T) {
	t.Parallel()

	tracker := mrp.NewAckTracker(0)
	tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: 7, Initiator: false}, 42, t0)

	counter, ok := tracker.Discharge(mrp.ExchangeKey{SessionID: 0, ExchangeID: 7, Initiator: false})
	if !ok {
		t.Fatal("Discharge should return true for present obligation")
	}
	if counter != 42 {
		t.Fatalf("counter=%d, want 42", counter)
	}
	if tracker.Pending() != 0 {
		t.Fatalf("Pending=%d after discharge, want 0", tracker.Pending())
	}
}

// TestDischargeAbsent verifies that Discharge returns
// (0, false) when no obligation exists for the exchange.
func TestDischargeAbsent(t *testing.T) {
	t.Parallel()

	tracker := mrp.NewAckTracker(0)
	counter, ok := tracker.Discharge(mrp.ExchangeKey{SessionID: 0, ExchangeID: 99, Initiator: false})
	if ok {
		t.Fatal("Discharge should return false for absent obligation")
	}
	if counter != 0 {
		t.Fatalf("counter=%d, want 0 for absent exchange", counter)
	}
}
