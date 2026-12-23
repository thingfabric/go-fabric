// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package btp

import (
	"fmt"

	"thingfabric.dev/go-fabric/transport/udp"
)

// maxInboundMessage is the largest message a session reassembles: the
// module's datagram bound, [udp.MaxDatagramSize], so a message over BLE is
// held to the size of one over UDP (TM R5 5a.5). The declared length is
// judged at the beginning segment; connectedhomeip bounds the reassembled
// data instead, by its one reassembly buffer, and refuses at the segment
// that overflows it, CHIP_ERROR_INBOUND_MESSAGE_TOO_BIG
// (src/ble/BtpEngine.cpp:305, src/ble/BtpEngine.cpp:312-331 at 043d5633); matter.js
// bounds it by the declared 16-bit length only
// (packages/protocol/src/ble/BtpSessionHandler.ts:337, :346-354 at
// effbe2151). The controller's channel holds the same bound
// (controller/ble Channel.deliver).
const maxInboundMessage = udp.MaxDatagramSize

// reassembler puts the segments of the peer's messages together, one message
// at a time. The zero value waits for a message to begin.
type reassembler struct {
	begun  bool
	length int // the length the beginning segment declared
	data   []byte
}

// add takes the segment pk carries; a packet that is an acknowledgement alone
// changes nothing. done reports that the segment completed msg.
func (r *reassembler) add(pk Packet) (msg []byte, done bool, err error) {
	h, segment := pk.Header, pk.Payload.SegmentPayload
	switch {
	case h.IsBeginningSegment:
		if r.begun {
			return nil, false, protocolError("a beginning segment before the last message was complete")
		}
		n := int(*pk.Payload.MessageLength)
		if n > maxInboundMessage {
			return nil, false, protocolError(fmt.Sprintf("BTP message length %d exceeds the %d-byte inbound bound", n, maxInboundMessage))
		}
		*r = reassembler{begun: true, length: n, data: segment}
	case h.IsContinuingSegment || h.IsEndingSegment:
		if !r.begun {
			return nil, false, protocolError("a segment of a message that never began")
		}
		if len(segment) == 0 {
			return nil, false, protocolError("an empty segment")
		}
		if n := len(r.data) + len(segment); n > r.length {
			return nil, false, protocolError(fmt.Sprintf("%d bytes received of a message of %d", n, r.length))
		}
		r.data = append(r.data, segment...)
	}
	if !h.IsEndingSegment {
		return nil, false, nil
	}
	if len(r.data) != r.length {
		return nil, false, protocolError(fmt.Sprintf("a complete message of %d bytes was announced with %d", len(r.data), r.length))
	}
	msg = r.data
	*r = reassembler{}
	return msg, true, nil
}
