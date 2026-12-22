// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build !windows

package udp

import (
	"net"

	"golang.org/x/net/ipv6"
)

// multicastSender needs no state off Windows: the egress interface is named
// by the IPV6_PKTINFO control message of each write, so no socket state
// changes and concurrent sends need no lock. Windows takes the other path
// (multicast_send_windows.go).
type multicastSender struct{}

// sendAll writes one datagram to dst on every interface of ifis, each
// leaving on its interface; it returns how many took it and the last
// error. The kernel refuses an index that names no interface.
func (*multicastSender) sendAll(pc *ipv6.PacketConn, ifis []net.Interface, payload []byte, dst *net.UDPAddr) (done int, lastErr error) {
	for _, ifi := range ifis {
		if _, err := pc.WriteTo(payload, &ipv6.ControlMessage{IfIndex: ifi.Index}, dst); err != nil {
			lastErr = err
			continue
		}
		done++
	}
	return done, lastErr
}
