// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package route_test

import (
	"net"
	"net/netip"
	"testing"

	"thingfabric.dev/go-fabric/transport/route"
)

// TestTransportNamesChannelType: the transports are matter.js's
// ChannelType values (packages/general/src/net/Channel.ts:13-17).
func TestTransportNamesChannelType(t *testing.T) {
	t.Parallel()
	for tr, want := range map[route.Transport]string{
		route.TransportUDP: "udp", route.TransportTCP: "tcp", route.TransportBLE: "ble", route.Transport(9): "transport(9)",
	} {
		if got := tr.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", tr, got, want)
		}
	}
}

// TestRouteEqualityIsTheCarrier: a route compares by value — the same UDP
// address is one route, the spellings of one IPv4 peer are one route, a
// zone tells two link-local routes apart, a TCP route is never a UDP
// route, and two connections to one address are two routes.
func TestRouteEqualityIsTheCarrier(t *testing.T) {
	t.Parallel()
	ap := netip.MustParseAddrPort("[fd00::1]:5540")
	if a, b := route.UDP(ap), route.UDP(ap); a != b {
		t.Error("one UDP address, two routes")
	}
	if route.UDP(netip.MustParseAddrPort("[::ffff:192.0.2.1]:5540")) != route.UDP(netip.MustParseAddrPort("192.0.2.1:5540")) {
		t.Error("an IPv4-mapped address is another route")
	}
	if route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: 5540, Zone: "eth0"}) == route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: 5540, Zone: "eth1"}) {
		t.Error("the zone is ignored")
	}
	if route.UDP(ap) == route.TCP(ap, 1) {
		t.Error("a TCP route equals the UDP route to its address")
	}
	if a, b, c := route.TCP(ap, 1), route.TCP(ap, 1), route.TCP(ap, 2); a == c || a != b {
		t.Error("the connection id does not tell connections apart")
	}
	if a, b, c := route.BLE("aa"), route.BLE("aa"), route.BLE("bb"); a == c || a != b {
		t.Error("BLE routes by peripheral")
	}
}

// TestRouteAccessors: what each route carries, and the zero route.
func TestRouteAccessors(t *testing.T) {
	t.Parallel()
	ap := netip.MustParseAddrPort("[fd00::1]:5540")
	for _, c := range []struct {
		name       string
		r          route.Route
		valid      bool
		transport  route.Transport
		addr       netip.AddrPort
		conn       uint64
		peripheral string
		str        string
		udpAddr    string
	}{
		{"udp", route.UDP(ap), true, route.TransportUDP, ap, 0, "", "[fd00::1]:5540", "[fd00::1]:5540"},
		{"tcp", route.TCP(ap, 3), true, route.TransportTCP, ap, 3, "", "tcp:[fd00::1]:5540#3", "[fd00::1]:5540"},
		{"tcp without a connection", route.TCP(ap, 0), false, route.TransportTCP, ap, 0, "", "<no route>", "[fd00::1]:5540"},
		{"ble", route.BLE("aa:bb"), true, route.TransportBLE, netip.AddrPort{}, 0, "aa:bb", "ble:aa:bb", ""},
		{"ble without a peripheral", route.BLE(""), false, route.TransportBLE, netip.AddrPort{}, 0, "", "<no route>", ""},
		{"zero", route.Route{}, false, route.TransportUDP, netip.AddrPort{}, 0, "", "<no route>", ""},
		{"nil socket address", route.FromUDPAddr(nil), false, route.TransportUDP, netip.AddrPort{}, 0, "", "<no route>", ""},
		{"socket address without an IP", route.FromUDPAddr(&net.UDPAddr{Port: 5540}), false, route.TransportUDP, netip.AddrPort{}, 0, "", "<no route>", ""},
	} {
		r := c.r
		if r.IsValid() != c.valid || r.Transport() != c.transport || r.AddrPort() != c.addr || r.Connection() != c.conn || r.Peripheral() != c.peripheral || r.String() != c.str {
			t.Errorf("%s: %+v valid %v %s", c.name, r, r.IsValid(), r)
		}
		got := ""
		if u := r.UDPAddr(); u != nil {
			got = u.String()
		}
		if got != c.udpAddr {
			t.Errorf("%s: UDPAddr %q, want %q", c.name, got, c.udpAddr)
		}
	}
}

// TestFromUDPAddrKeepsTheZone: a link-local socket address keeps its zone.
func TestFromUDPAddrKeepsTheZone(t *testing.T) {
	t.Parallel()
	r := route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: 5540, Zone: "eth0"})
	if r.AddrPort().Addr().Zone() != "eth0" || r.UDPAddr().Zone != "eth0" || r.String() != "[fe80::1%eth0]:5540" {
		t.Fatalf("route %v", r)
	}
}
