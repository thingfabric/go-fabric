// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Copyright 2014-2017 Nest Labs, Inc, Apache-2.0.

package btp

import (
	"bytes"
	"context"
	"testing"
	"time"
)

// TestSession_RepeatedAckIsRefused: an ack number the peer has sent before
// is a protocol error that closes the session and drops the connection —
// it is no progress and does not restart the ack-received timer.
// connectedhomeip refuses it the same way (src/ble/BtpEngine.cpp:142-162
// IsValidAck, BtpEngine.cpp:169 BLE_ERROR_INVALID_ACK; the error closes the end point,
// BLEEndPoint.cpp:1293-1297 at 043d5633); matter.js accepts it
// (packages/protocol/src/ble/BtpSessionHandler.ts:310-327 at effbe2151).
func TestSession_RepeatedAckIsRefused(t *testing.T) {
	t.Parallel()
	clk := newFakeClock()
	f, o := acceptFake(t, clk)
	f.write(handshakeRequest(100))
	f.subscribe(100)
	conn := o.conn(t)

	// The central acknowledges the handshake response (sequence 0).
	f.write(mustEncode(t, Packet{
		Header:  Header{HasAckNumber: true, IsBeginningSegment: true, IsEndingSegment: true},
		Payload: Payload{AckNumber: u8(0), SequenceNumber: 0, MessageLength: u16(1), SegmentPayload: []byte{1}},
	}))
	// The peripheral's sequence 1 is outstanding from here on.
	if err := conn.Send([]byte{0xAA}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(AckTimeout - time.Second)
	if f.isGone() {
		t.Fatal("the connection went before the ack-received timeout")
	}
	// A stand-alone ack that repeats the ack number 0.
	f.write(mustEncode(t, Packet{
		Header:  Header{HasAckNumber: true},
		Payload: Payload{AckNumber: u8(0), SequenceNumber: 1},
	}))
	s := conn.Session()
	s.mu.Lock()
	active := s.state == sessionOpen
	s.mu.Unlock()
	if active {
		t.Fatal("the session is still active after a repeated ack number")
	}
	// The server drops the connection on its own goroutine.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-f.Disconnected():
	case <-ctx.Done():
		t.Fatal("the connection was kept after a repeated ack number")
	}
}

// TestSession_AcksWhatArrivedWhileAnAckWasWritten: a packet that arrives while
// a stand-alone acknowledgement is being written is acknowledged itself, at the
// latest one [SendAckTimeout] later. The peer closes a session whose packet
// stays unacknowledged.
func TestSession_AcksWhatArrivedWhileAnAckWasWritten(t *testing.T) {
	t.Parallel()
	f := newMMH(t)
	f.message = func([]byte) error { return nil }
	var acks recorder
	f.write = func(b []byte) error {
		if acks.add(b) == 1 {
			return f.s.HandleIncoming(singleSegment(t, nil, 1, []byte{2}))
		}
		return nil
	}
	if err := f.s.HandleIncoming(singleSegment(t, u8(0), 0, []byte{1})); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(SendAckTimeout)
	waitFor(t, func() bool { return acks.len() == 1 })
	f.clock.Advance(SendAckTimeout)
	waitFor(t, func() bool { return acks.len() == 2 })
	for i, want := range [][]byte{{0x08, 0, 1}, {0x08, 1, 2}} {
		if got := acks.at(i); !bytes.Equal(got, want) {
			t.Errorf("ack %d is % x, want % x", i, got, want)
		}
	}
}
