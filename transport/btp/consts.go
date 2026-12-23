// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package btp

import (
	"strings"
	"time"
)

// The Matter BLE service and its characteristics. Mirrors matter.js
// packages/protocol/src/ble/BleConsts.ts:12-30 (MatterBle.SERVICE_UUID_SHORT,
// SERVICE_UUID, isServiceUuid, C1/C2/C3_CHARACTERISTIC_UUID) at effbe2151.
const (
	// ServiceUUIDShort is what an advertisement has room for.
	ServiceUUIDShort = "fff6"
	// ServiceUUID is ServiceUUIDShort in the Bluetooth base UUID.
	ServiceUUID = "0000fff6-0000-1000-8000-00805f9b34fb"
	// C1CharacteristicUUID is the characteristic the central writes to.
	C1CharacteristicUUID = "18EE2EF5-263D-4559-959F-4F9C429F9D11"
	// C2CharacteristicUUID is the characteristic the peripheral indicates on.
	C2CharacteristicUUID = "18EE2EF5-263D-4559-959F-4F9C429F9D12"
	// C3CharacteristicUUID carries the additional commissioning data.
	C3CharacteristicUUID = "64630238-8772-45F2-B87D-748A83218F04"
)

// IsServiceUUID reports whether uuid names the Matter BLE service, in its
// short or its full form, in any case (BleConsts.ts:23-26).
func IsServiceUUID(uuid string) bool {
	l := strings.ToLower(uuid)
	return l == ServiceUUIDShort || l == ServiceUUID
}

// Segment sizes, window sizes and timers. Mirrors matter.js
// BleConsts.ts:32-82 at effbe2151, value for value.
const (
	// MinimumATTMTU is the 23-byte minimum ATT_MTU less the 3-byte ATT
	// operation header (BleConsts.ts:32), the smallest BTP segment.
	MinimumATTMTU = 20
	// MaximumBTPMTU is the largest BTP segment (BleConsts.ts:33).
	MaximumBTPMTU = 244
	// MaximumATTMTU is the ATT_MTU at which segments have their full size
	// (BleConsts.ts:34).
	MaximumATTMTU = MaximumBTPMTU + 3
	// MinimumBTPSegmentSize is the size below which a segment could not carry
	// any of the message, its header alone taking 5 bytes; a handshake
	// response with less is refused. Mirrors matter.js BleConsts.ts:36-37
	// (MINIMUM_BTP_SEGMENT_SIZE).
	MinimumBTPSegmentSize = 6

	// MaximumWindowSize is the server's maximum window size (BleConsts.ts:47).
	MaximumWindowSize = 255
	// WindowNoAckSendThreshold keeps one slot of the peer's window for a
	// packet with an acknowledgement, or both sides could come to wait for
	// each other (§4.19.4.7, BleConsts.ts:50).
	WindowNoAckSendThreshold = 1
	// ImmediateAckWindowThreshold is the number of free local-window slots
	// at or below which a pending acknowledgement goes out at once
	// (§4.19.4.8, BleConsts.ts:53).
	ImmediateAckWindowThreshold = 2

	// ConnRspTimeout is how long a central waits for the handshake
	// response (BleConsts.ts:59).
	ConnRspTimeout = 15 * time.Second
	// AckTimeout is the acknowledgement-received timer (§4.19.4.8, BleConsts.ts:65).
	AckTimeout = 15 * time.Second
	// SendAckTimeout is the longest a received segment waits for its
	// acknowledgement, a third of AckTimeout (BleConsts.ts:67).
	SendAckTimeout = AckTimeout / 3
	// ConnIdleTimeout is how long a central's session may send no unique
	// data before it closes (BleConsts.ts:73).
	ConnIdleTimeout = 60 * time.Second

	// MaxMatterPayloadSize is the largest Matter message BTP carries, one
	// UDP message (BleConsts.ts:82; MAX_UDP_MESSAGE_SIZE = 1280 - 48,
	// packages/general/src/net/udp/UdpSocket.ts:12).
	MaxMatterPayloadSize = 1280 - 48
)

// SupportedVersions are the BTP versions this implementation speaks,
// highest first (BleConsts.ts:76).
var SupportedVersions = []int{4}

// SegmentSizeFromATTMTU is what one ATT operation can carry, less the 3 bytes
// of its own header, within [MinimumATTMTU, MaximumBTPMTU] (§4.19.3.1,
// BleConsts.ts:40-45).
func SegmentSizeFromATTMTU(attMTU int) int {
	s := attMTU - 3
	if s < MinimumATTMTU {
		return MinimumATTMTU
	}
	if s > MaximumBTPMTU {
		return MaximumBTPMTU
	}
	return s
}
