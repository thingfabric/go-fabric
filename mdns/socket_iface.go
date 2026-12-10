// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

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
// (packages/nodejs/src/net/NodeJsNetwork.ts:144-166 at db91886c), which
// NodeJsUdpSocket.onData asks for every datagram (NodeJsUdpSocket.ts:227):
// a scoped (link-local IPv6) source names its interface by its zone
// (:145-147); any other source belongs to the first interface, in the
// table's order, one of whose networks contains it (:149-157). Go names
// the zone by the interface's name, or by its index in decimal when the
// name is unknown (net/interface.go ipv6ZoneCache.name). matter.js's last
// case — an unmatched ULA source taken as the default interface
// (:158-163) — has no counterpart: the responder answers on the link a
// query came from, and a default interface is not a link, so such a
// datagram is dropped like any other without an interface (serve).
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
