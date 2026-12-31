// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// ifaceNets is one interface of the host's table as the receive side
// judges a source by it: its index, its name and the networks of its
// addresses.
type ifaceNets struct {
	index int
	name  string
	nets  []*net.IPNet
}

// ifaceTable is the host's interface table, read at most once per
// [ifaceTableTTL]: listing the interfaces and their addresses costs system
// calls for each of them, too much for every datagram on a busy link.
// matter.js caches its answer per source for five minutes (NodeJsNetwork.ts:
// 131-136 at 2fc8945be). The zero value is ready for use.
type ifaceTable struct {
	mu    sync.Mutex
	table []ifaceNets
	taken time.Time
	read  bool
}

// ifaceTableTTL bounds how long an interface's new address or a new
// interface goes unseen by the receive side.
const ifaceTableTTL = 5 * time.Second

// interfaces is the table, read again once it is older than [ifaceTableTTL].
// A failed read keeps the last table and is tried again on the next datagram.
func (t *ifaceTable) interfaces(clk clock.Clock) []ifaceNets {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.read && clock.Since(clk, t.taken) < ifaceTableTTL {
		return t.table
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return t.table
	}
	table := make([]ifaceNets, 0, len(ifaces))
	for _, ifi := range ifaces {
		table = append(table, ifaceNets{index: ifi.Index, name: ifi.Name, nets: hostIfaceOf(ifi).nets})
	}
	t.table, t.taken, t.read = table, clk.Now(), true
	return table
}

// onHostLink reports whether a querier takes a message from ip: from an
// address of a link of the host whose interfaces are table (onLink), or from an
// IPv6 unique local address that starts with fd. The sockets bind the wildcard
// address, so a datagram sent by unicast to port 5353 from anywhere reaches
// them (RFC 6762 §11).
//
// It is matter.js's rule: a message whose source is on no interface's network
// is dropped before its cache sees it (packages/general/src/net/udp/
// UdpMulticastServer.ts:142-156, onMessage at 2fc8945be), except one from an address with
// fd, which counts as one of the default interface
// (packages/nodejs/src/net/NodeJsNetwork.ts:158-163, getNetInterfaceForRemoteAddress at 2fc8945be): a device may
// have such an address of a prefix this host has none of. As there, the source
// is judged by every interface of the host, not by the one it arrived on, so
// an answer is taken where two interfaces share a link.
func onHostLink(ip net.IP, table []ifaceNets) bool {
	if v6 := ip.To16(); ip.To4() == nil && v6 != nil && v6[0] == 0xfd {
		return true
	}
	return onLink(ip, nil) || slices.ContainsFunc(table, func(ifi ifaceNets) bool { return onLink(ip, ifi.nets) })
}

// interfaceOfSource is the index of the interface a datagram from src
// arrived on, judged from src alone, or 0 when src names none. It mirrors
// matter.js NodeJsNetwork.getNetInterfaceForRemoteAddress
// (packages/nodejs/src/net/NodeJsNetwork.ts:144-166 at 2fc8945be), which
// NodeJsUdpSocket.onData asks, through a five-minute cache per source
// address (:125-136), for a datagram on a socket that was not created on
// one interface (NodeJsUdpSocket.ts:227):
// a scoped (link-local IPv6) source names its interface by its zone
// (:145-147); any other source belongs to the first interface, in the
// table's order, one of whose networks contains it (:149-157). Go names
// the zone by the interface's name, or by its index in decimal when the
// name is unknown (net/interface.go ipv6ZoneCache.name). matter.js's last
// case — an unmatched ULA source taken as the "default interface", the
// empty name (:158-163) — is a querier's ([onHostLink]) and needs no
// counterpart on the responder: the empty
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
