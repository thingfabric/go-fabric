// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake_test

import (
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// copiesOf counts how often conn receives a message of opcode, the first
// transmission included, until want copies arrived or within is over. It
// acknowledges none.
func copiesOf(conn *net.UDPConn, opcode mrp.SCOpcode, want int, within time.Duration) int {
	copies := 0
	buf := make([]byte, 2048)
	_ = conn.SetReadDeadline(time.Now().Add(within))
	for copies < want {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		if op, _, ok := unsecuredMessage(buf[:n]); ok && op == opcode {
			copies++
		}
	}
	return copies
}

// TestCASEServerTimesARejectedSigma1ByTheDefaults: the intervals a Sigma1
// states time the answer once the Sigma1 named a fabric of ours; the report
// for one that named none is retransmitted at the default intervals. Mirrors
// matter.js packages/protocol/src/session/case/CaseServer.ts:145-155, :181
// and :247 at effbe2151 (#adoptPeerTimingParameters and its two callers).
func TestCASEServerTimesARejectedSigma1ByTheDefaults(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reject bool
		answer mrp.SCOpcode
		// copies of the answer within the window: 2 when the defaults time
		// it, 1 when the hour the Sigma1 states does.
		copies int
		within time.Duration
	}{
		{"rejected", true, mrp.SCOpcodeStatusReport, 2, 10 * time.Second},
		{"accepted", false, mrp.SCOpcodeSigma2, 1, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newResponderRig(t)
			captured := captureSigma1(t, r)
			hdr, hl, err := message.UnmarshalHeader(captured)
			if err != nil {
				t.Fatal(err)
			}
			_, pl, err := message.UnmarshalProtocolHeader(captured[hl:])
			if err != nil {
				t.Fatal(err)
			}
			s1, err := sigma.UnmarshalSigma1(captured[hl+pl:])
			if err != nil {
				t.Fatal(err)
			}
			const hour = uint32(3_600_000)
			s1.InitiatorSessionParams = &sessionparams.Parameters{SessionIdleInterval: hour, SessionActiveInterval: hour, SessionActiveThreshold: 4000}
			if tc.reject {
				s1.DestinationID[0] ^= 0xFF
			}
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			datagram := append(headerBytes(hdr), captured[hl:hl+pl]...)
			if _, err := conn.WriteToUDP(append(datagram, s1.Marshal()...), r.serverAddr); err != nil {
				t.Fatal(err)
			}
			if got := copiesOf(conn, tc.answer, 2, tc.within); got != tc.copies {
				t.Fatalf("%d copies of the unacknowledged answer %#x within %v, want %d", got, tc.answer, tc.within, tc.copies)
			}
		})
	}
}
