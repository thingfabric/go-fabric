// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/message"
)

// packetBytes encodes hdr through [message.Header.MarshalPacket], which
// refuses what matter.js refuses to encode, and appends tail — the
// plaintext of an unsecured frame or the ciphertext of a secure one.
func packetBytes(hdr message.Header, tail []byte) ([]byte, error) {
	b, err := hdr.MarshalPacket()
	if err != nil {
		return nil, err
	}
	return append(b, tail...), nil
}

// payloadBytes encodes proto through [message.ProtocolHeader.MarshalPayload],
// which refuses what matter.js refuses to encode, and appends payload.
func payloadBytes(proto message.ProtocolHeader, payload []byte) ([]byte, error) {
	b, err := proto.MarshalPayload()
	if err != nil {
		return nil, err
	}
	return append(b, payload...), nil
}

// secureHeader is the message header of a send on sess, the session this
// node knows as sessionID: it names the peer's session id, which the peer
// resolves on inbound, and ours only when the peer's was never learned
// (see [Bridge.sendReply]).
func secureHeader(sess *channel.Session, sessionID datatype.SessionID) message.Header {
	if peerID := sess.PeerSessionID(); peerID != 0 {
		return message.Header{SessionID: peerID}
	}
	return message.Header{SessionID: sessionID}
}
