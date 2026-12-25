// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package client

// A port of matter.js packages/protocol/test/securechannel/SecureChannelProtocolTest.ts
// at effbe2151. matter.js hands a Check-In to SecureChannelProtocol.onNewExchange,
// which offers the payload to the FabricIcd of each fabric with ICD state
// until one takes it, sends nothing and closes the exchange. Go splits the
// path: the exchange manager's half —
// nothing sent, the exchange and the inbound session closed — is held by
// client/exchange's TestCheckInReachesTheReceiver; this port drives the
// registry's half, receiveCheckIn over the ICD peer tables of its fabrics.

import (
	"log/slog"
	"reflect"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/icd/checkin"
)

func TestSecureChannelCheckInRoutingParity(t *testing.T) {
	t.Parallel()
	// A key of connectedhomeip's Check-In vectors,
	// src/protocols/secure_channel/tests/CheckIn_Message_test_vectors.h at
	// 043d5633.
	key := []byte{0xd9, 0x0e, 0x13, 0x18, 0x0d, 0x00, 0xba, 0xad, 0xd2, 0x0c, 0xf5, 0xed, 0x49, 0x13, 0xd3, 0xff}
	registry := func(tables map[datatype.FabricIndex]*icd.PeerTable) *Registry {
		return &Registry{log: slog.New(slog.DiscardHandler), icdTables: tables}
	}
	t.Run("SecureChannelProtocol — ICD Check-In routing", func(t *testing.T) {
		t.Parallel()
		t.Run("routes a check-in to the owning fabric peer", func(t *testing.T) {
			t.Parallel()
			table := icd.NewPeerTable(clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), nil)
			var received []icd.ReceivedCheckIn
			table.AddPeer(icd.Peer{PeerNodeID: 11, Key: key, CounterStart: 10}, func(c icd.ReceivedCheckIn) { received = append(received, c) })
			payload, err := checkin.EncodeICD(key, 12, 5000)
			if err != nil {
				t.Fatal(err)
			}
			if !registry(map[datatype.FabricIndex]*icd.PeerTable{1: table}).receiveCheckIn(payload) {
				t.Fatal("not routed")
			}
			if want := []icd.ReceivedCheckIn{{PeerNodeID: 11, Counter: 12, ActiveModeThreshold: 5000}}; !reflect.DeepEqual(received, want) {
				t.Fatalf("received %+v", received)
			}
		})
		t.Run("silently drops a check-in matching no peer", func(t *testing.T) {
			t.Parallel()
			payload, err := checkin.EncodeICD(key, 12, 5000)
			if err != nil {
				t.Fatal(err)
			}
			// A fabric whose ICD state was never touched.
			r := registry(map[datatype.FabricIndex]*icd.PeerTable{1: icd.NewPeerTable(clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), nil)})
			if r.receiveCheckIn(payload) {
				t.Fatal("routed")
			}
		})
	})
}
