// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"net"
	"strconv"
)

// ifaceNets is one interface of the host's table as the receive side
// needs it where no control message names the receiving interface
// (Windows, socket_iface_windows.go): its index, its name and the
// networks of its addresses.
type ifaceNets struct {
	index int
	name  string
	nets  []*net.IPNet
}

// interfaceOfSource is the index of the interface a datagram from src
// arrived on, judged from src alone, or 0 when src names none. It mirrors
// matter.js NodeJsNetwork.getNetInterfaceForRemoteAddress
// (packages/nodejs/src/net/NodeJsNetwork.ts:144-166 at effbe2151), which
// NodeJsUdpSocket.onData asks, through a five-minute cache per source
// address (:125-136), for a datagram on a socket that was not created on
// one interface (NodeJsUdpSocket.ts:227):
// a scoped (link-local IPv6) source names its interface by its zone
// (:145-147); any other source belongs to the first interface, in the
// table's order, one of whose networks contains it (:149-157). Go names
// the zone by the interface's name, or by its index in decimal when the
// name is unknown (net/interface.go ipv6ZoneCache.name). matter.js's last
// case — an unmatched ULA source taken as the "default interface", the
// empty name (:158-163) — needs no counterpart on the responder: the empty
// name passes UdpMulticastServer's undefined check
// (packages/general/src/net/udp/UdpMulticastServer.ts:143-156), but its
// InterfaceResponder finds no interface details under it
// (NodeJsNetwork.ts:207-209, packages/protocol/src/mdns/InterfaceResponder.ts:189,
// :206-214) and answers nothing (:254-259, :796-800). Such a datagram is
// dropped here like any other without an interface (serve).
func interfaceOfSource(src *net.UDPAddr, table []ifaceNets) int {
	if src == nil {
		return 0
	}
	if src.Zone != "" {
		for _, ifi := range table {
			if ifi.name == src.Zone {
				return ifi.index
			}
		}
		if index, err := strconv.Atoi(src.Zone); err == nil {
			for _, ifi := range table {
				if ifi.index == index {
					return index
				}
			}
		}
		return 0
	}
	for _, ifi := range table {
		for _, n := range ifi.nets {
			if n.Contains(src.IP) {
				return ifi.index
			}
		}
	}
	return 0
}
