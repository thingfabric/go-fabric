// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build !windows

package udp

import (
	"net"

	"golang.org/x/net/ipv6"
)

// sendOnInterface writes one datagram to dst leaving on ifi, named by the
// IPV6_PKTINFO control message of this one write: no socket state changes,
// so concurrent sends need no lock. The kernel refuses an index that names
// no interface. Windows takes the other path (multicast_send_windows.go).
func sendOnInterface(pc *ipv6.PacketConn, ifi *net.Interface, payload []byte, dst *net.UDPAddr) error {
	_, err := pc.WriteTo(payload, &ipv6.ControlMessage{IfIndex: ifi.Index}, dst)
	return err
}
