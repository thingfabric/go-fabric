// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

//go:build !windows

package mdns

import (
	"net"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"thingfabric.dev/go-fabric/clock"
)

// ifaceIO names the interface of a datagram off Windows: the kernel
// reports the receiving interface in the IP_PKTINFO / IPV6_PKTINFO
// control message, and each write names its egress interface in its own
// control message, so no socket state changes and concurrent sends need
// no lock. Windows takes the other path (socket_iface_windows.go, #744).
type ifaceIO struct{}

// reportInterface4 / reportInterface6 ask the kernel for the receiving
// interface of every datagram.
func reportInterface4(pc *ipv4.PacketConn) error {
	return pc.SetControlMessage(ipv4.FlagInterface, true)
}

func reportInterface6(pc *ipv6.PacketConn) error {
	return pc.SetControlMessage(ipv6.FlagInterface, true)
}

// receivedOn is the interface a datagram arrived on: the control
// message's, 0 when there was none.
func (*ifaceIO) receivedOn(cmIndex int, _ net.Addr, _ *ifaceTable, _ clock.Clock) int { return cmIndex }

// multicast4 / multicast6 send pkt to the mDNS group on the interface
// ifIndex.
func (*ifaceIO) multicast4(pc *ipv4.PacketConn, pkt []byte, ifIndex int) error {
	_, err := pc.WriteTo(pkt, &ipv4.ControlMessage{IfIndex: ifIndex}, mdnsGroup4)
	return err
}

func (*ifaceIO) multicast6(pc *ipv6.PacketConn, pkt []byte, ifIndex int) error {
	_, err := pc.WriteTo(pkt, &ipv6.ControlMessage{IfIndex: ifIndex}, mdnsGroup6)
	return err
}

// unicast4 / unicast6 send pkt to dst out of the interface ifIndex.
func (*ifaceIO) unicast4(pc *ipv4.PacketConn, pkt []byte, ifIndex int, dst *net.UDPAddr) error {
	_, err := pc.WriteTo(pkt, &ipv4.ControlMessage{IfIndex: ifIndex}, dst)
	return err
}

func (*ifaceIO) unicast6(pc *ipv6.PacketConn, pkt []byte, ifIndex int, dst *net.UDPAddr) error {
	_, err := pc.WriteTo(pkt, &ipv6.ControlMessage{IfIndex: ifIndex}, dst)
	return err
}
