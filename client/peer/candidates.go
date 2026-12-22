// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"net"
	"net/netip"
	"strconv"

	"thingfabric.dev/go-fabric/client/discovery"
)

// What an address is. A connection process, the peer's proven host and its
// Busy hold compare addresses by IP, zone and port, and nothing leaves one
// of the three out: a link-local address on two interfaces is two
// addresses, and may be two nodes. matter.js identifies an address the same
// way, by its text with the zone
// (packages/general/src/net/ServerAddress.ts:98-103, :131-134 at
// effbe2151). The zone names an interface, and the two sources of an
// address have to name it alike: discovery takes the name of the interface
// a record arrived on (in matter.js
// packages/general/src/net/dns-sd/IpService.ts:392-404, the name from
// packages/nodejs/src/net/NodeJsNetwork.ts:144-147), a session's address
// comes from the socket. Go's socket falls back to the interface's index
// where it knows no name; addressOf brings such an address to the name.

// addressOf is a socket's address — a session's, the stored operational
// one — as a discovered one.
func addressOf(u *net.UDPAddr) discovery.Address {
	ip, _ := netip.AddrFromSlice(u.IP)
	return discovery.Address{IP: named(ip.Unmap().WithZone(u.Zone)), Port: uint16(u.Port)} //nolint:gosec // a UDP port
}

// named is ip with a zone that is an interface's index replaced by the
// interface's name. A zone stays that is an interface's name, a number too,
// or the index of none.
func named(ip netip.Addr) netip.Addr {
	index, err := strconv.Atoi(ip.Zone())
	if err != nil {
		return ip
	}
	if _, err := net.InterfaceByName(ip.Zone()); err == nil {
		return ip
	}
	ifi, err := net.InterfaceByIndex(index)
	if err != nil {
		return ip
	}
	return ip.WithZone(ifi.Name)
}
