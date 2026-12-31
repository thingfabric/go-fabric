// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package netiface

import "net/netip"

// The two IPv4 blocks that name no host a datagram could be sent to and
// that net/netip has no predicate for. Each is an entry of the IANA IPv4
// Special-Purpose Address Registry as RFC 6890 §2.2.2 populates it, with
// "Destination: False", and the registry names the defining text.
var (
	// ipv4ThisNetwork is 0.0.0.0/8, "This host on this network" (RFC 6890
	// Table 1): RFC 1122 §3.2.1.3, cases (a) { 0, 0 } and (b)
	// { 0, <Host-number> }, "Specified host on this network. It MUST NOT
	// be sent, except as a source address as part of an initialization
	// procedure by which the host learns its full IP address."
	ipv4ThisNetwork = netip.MustParsePrefix("0.0.0.0/8")
	// ipv4Reserved is 240.0.0.0/4, "Reserved" (RFC 6890 Table 15): RFC
	// 1112 §4, "Class E IP addresses, i.e., those with "1111" as their
	// high-order four bits, are reserved for future addressing modes."
	// The limited broadcast 255.255.255.255 is its last address.
	ipv4Reserved = netip.MustParsePrefix("240.0.0.0/4")
)

// Unicast reports whether ip can be the destination of a
// datagram to one host. The classes are net/netip's where it has them:
// [netip.Addr.IsGlobalUnicast] is false for the zero Addr, the unspecified
// address of either family, multicast and the IPv4 limited broadcast — and
// for loopback and link-local unicast, which are destinations of one host
// and are taken back in. In IPv4 the two blocks the package does not
// classify are refused beside them: ipv4ThisNetwork and ipv4Reserved. An
// IPv4-mapped address is judged as its IPv4 address, and a zone is set
// aside (the package compares "::%zone" unequal to the unspecified
// address). A directed broadcast cannot be told from a host address
// without the subnet and is not looked for.
//
// It holds for an address the DNS-SD cache takes from a record, a hint of
// client/peer and an address a device reports to the commissioner.
//
// Loopback is admitted from every source, a discovered record or a hint
// any host on the link may send included: what such an address steers is
// a Sigma1 to the port the record names on this host, a handshake that
// fails at any service that is not a Matter node, and a controller and a
// device on one host — the examples, fabrictest — reach each other only over it
// (deliberate, accepted).
//
// matter.js has no such filter to mirror: it takes no hinted address, and
// a discovered A or AAAA record's value becomes an address as it stands
// (packages/general/src/net/dns-sd/IpService.ts:392-407 at 2fc8945be, ipOf:
// only a zone is added to fe80::/10).
func Unicast(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	if !ip.IsGlobalUnicast() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
		return false
	}
	return !ipv4ThisNetwork.Contains(ip) && !ipv4Reserved.Contains(ip)
}
