// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"fmt"
	"net"

	"thingfabric.dev/go-fabric/transport/message"
)

// strayDatagram describes a datagram a test's peer socket could not place —
// a session it does not hold, a payload it cannot decrypt — for the
// failure: who sent it, against the bridge's address the test expects it
// from, and, when it travels unsecured, its protocol header. Under
// parallel load the loopback ports of closed sockets are handed out again,
// and a datagram from another test's bridge reaching the new holder would
// show here as a source that is not the expected one (issue #654).
func strayDatagram(conn deadlineConn, src *net.UDPAddr, want string, datagram []byte) string {
	s := fmt.Sprintf("from %v, expected from %s, at %v, %d bytes", src, want, conn.LocalAddr(), len(datagram))
	if src != nil && src.String() != want {
		s += ", NOT FROM THE EXPECTED SENDER"
	}
	hdr, n, err := message.UnmarshalHeader(datagram)
	if err != nil {
		return s + fmt.Sprintf(", header: %v", err)
	}
	s += fmt.Sprintf(", session %d, counter %d", hdr.SessionID, hdr.MessageCounter)
	if hdr.SessionID != 0 {
		return s
	}
	proto, _, err := message.UnmarshalProtocolHeader(datagram[n:])
	if err != nil {
		return s + fmt.Sprintf(", protocol header: %v", err)
	}
	return s + fmt.Sprintf(", unsecured protocol %#x opcode %#x exchange %#x", proto.ProtocolID, proto.Opcode, proto.ExchangeID)
}
