// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction_test

import "thingfabric.dev/go-fabric/transport/message"

// headerBytes encodes a message header through [message.Header.MarshalPacket]
// or a protocol header through [message.ProtocolHeader.MarshalPayload], as
// a production sender does, and panics on a header the encoder refuses: a
// test that needs a refused shape on the wire builds its bytes by hand.
func headerBytes[H message.Header | message.ProtocolHeader](h H) []byte {
	var (
		b   []byte
		err error
	)
	switch v := any(h).(type) {
	case message.Header:
		b, err = v.MarshalPacket()
	case message.ProtocolHeader:
		b, err = v.MarshalPayload()
	}
	if err != nil {
		panic(err)
	}
	return b
}
