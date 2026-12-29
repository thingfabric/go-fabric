// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"bytes"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestCheckInReachesTheReceiver holds #handleIcdCheckIn,
// SecureChannelProtocol.ts:135-166: an unsecured ICD Check-In goes to the
// receiver, nothing is sent back, and the exchange closes; the inbound
// session closes after it (session.initiateClose,
// ExchangeManager.ts:250-255); without a receiver the Check-In is dropped.
func TestCheckInReachesTheReceiver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		checkIn := func(counter datatype.MessageCounter) {
			hdr := message.Header{MessageCounter: counter, HasSourceNodeID: true, SourceNodeID: 0xBBBB}
			proto := message.ProtocolHeader{Initiator: true, Opcode: uint8(mrp.SCOpcodeIcdCheckIn), ExchangeID: datatype.ExchangeID(0x5000 + uint16(counter)), ProtocolID: mrp.SecureChannelProtocolID}
			m.HandleMessage(append(append(headerBytes(hdr), headerBytes(proto)...), 0x01, 0x02, 0x03), peerAddr)
		}

		checkIn(1) // no receiver: dropped
		conn.none(t)
		waitNoInbound(t, m)

		var mu sync.Mutex
		var got [][]byte
		m.SetCheckInReceiver(func(payload []byte) bool {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, bytes.Clone(payload))
			return len(got) == 1
		})
		checkIn(2)
		checkIn(3)
		synctest.Wait()
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n != 2 {
			t.Fatalf("%d Check-Ins received", n)
		}
		mu.Lock()
		first := got[0]
		mu.Unlock()
		if !bytes.Equal(first, []byte{1, 2, 3}) {
			t.Fatalf("payload %x", first)
		}
		conn.none(t)
		waitNoInbound(t, m)
		m.SetCheckInReceiver(nil)
		checkIn(4)
		conn.none(t)
	})
}
