// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package route names the carrier a Matter session runs on: its
// transport, the peer's address on it and, for a connection, which
// connection. A [Route] is a comparable value — two routes are the same
// carrier exactly when they are equal — so a session table, a channel
// table or a log line keys on it without a pointer's identity standing
// in for the carrier.
//
// matter.js makes the carrier a property of the session: a session holds
// its channel (packages/protocol/src/session/Session.ts:50, the channel
// getter :361) and the channel names its type
// (packages/protocol/src/protocol/MessageChannel.ts:74), one of
// ChannelType's udp, ble and tcp (packages/general/src/net/Channel.ts:13-17);
// the address a peer is reached at carries the same type
// (packages/general/src/net/ServerAddress.ts:52, :55, :58, the union :62).
// [Transport] is that ChannelType and [Route] the session's carrier.
//
// The package is role-neutral: the client stack's sessions carry a route,
// and a device-side session can carry the same value. It imports the
// standard library only.
package route

import (
	"fmt"
	"net"
	"net/netip"
)

// Transport is the kind of carrier — matter.js ChannelType
// (packages/general/src/net/Channel.ts:13-17). The zero value is UDP.
type Transport uint8

// The transports.
const (
	TransportUDP Transport = iota
	TransportTCP
	TransportBLE
)

// String is the transport's ChannelType value: "udp", "tcp" or "ble".
func (t Transport) String() string {
	switch t {
	case TransportTCP:
		return "tcp"
	case TransportBLE:
		return "ble"
	case TransportUDP:
		return "udp"
	}
	return fmt.Sprintf("transport(%d)", uint8(t))
}

// Route is the carrier of a session: its transport, the peer's IP address
// and port for UDP and TCP, the connection a TCP route names, and the
// peripheral a BLE route runs to. The zero value is no route
// ([Route.IsValid] is false).
//
// Equality is identity: a UDP route equals every UDP route to the same
// address, and never a TCP route, whatever its address — a connection is
// told apart by its id, so two connections to one address are two
// routes.
type Route struct {
	transport  Transport
	addr       netip.AddrPort
	conn       uint64
	peripheral string
}

// UDP is the route to addr over UDP. An IPv4-mapped IPv6 address is
// unmapped, so the two spellings of one IPv4 peer are one route.
func UDP(addr netip.AddrPort) Route {
	return Route{transport: TransportUDP, addr: unmap(addr)}
}

// FromUDPAddr is [UDP] for a socket address; nil is the zero Route.
func FromUDPAddr(a *net.UDPAddr) Route {
	if a == nil {
		return Route{}
	}
	ip, ok := netip.AddrFromSlice(a.IP)
	if !ok {
		return Route{}
	}
	return UDP(netip.AddrPortFrom(ip.WithZone(a.Zone), uint16(a.Port))) //nolint:gosec // a socket port is 16 bits
}

// TCP is the route of connection id to remote over TCP. id tells the
// connection apart from every other one to the same address; it is the
// owner's to allocate and never 0.
func TCP(remote netip.AddrPort, id uint64) Route {
	return Route{transport: TransportTCP, addr: unmap(remote), conn: id}
}

// BLE is the route to the BLE peripheral at the given address (its
// platform name, as the central reports it).
func BLE(peripheral string) Route {
	return Route{transport: TransportBLE, peripheral: peripheral}
}

func unmap(a netip.AddrPort) netip.AddrPort {
	if !a.Addr().Is4In6() {
		return a
	}
	return netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
}

// IsValid reports whether r names a carrier: a UDP or TCP route with an
// address, a TCP route with a connection id, a BLE route with a
// peripheral.
func (r Route) IsValid() bool {
	switch r.transport {
	case TransportUDP:
		return r.addr.IsValid()
	case TransportTCP:
		return r.addr.IsValid() && r.conn != 0
	case TransportBLE:
		return r.peripheral != ""
	}
	return false
}

// Transport is the route's transport.
func (r Route) Transport() Transport { return r.transport }

// AddrPort is the peer's IP address and port, the zero value for a BLE
// route.
func (r Route) AddrPort() netip.AddrPort { return r.addr }

// UDPAddr is the peer's address as a socket address — the destination a
// datagram socket takes — nil when the route has no IP address.
func (r Route) UDPAddr() *net.UDPAddr {
	if !r.addr.IsValid() {
		return nil
	}
	return net.UDPAddrFromAddrPort(r.addr)
}

// Connection is the id of the connection a TCP route names, 0 otherwise.
func (r Route) Connection() uint64 { return r.conn }

// Peripheral is the BLE peripheral's address, empty otherwise.
func (r Route) Peripheral() string { return r.peripheral }

// String is the route for a log line: the address for UDP, "tcp:" with
// the address and "#" with the connection id for TCP, "ble:" with the
// peripheral for BLE.
func (r Route) String() string {
	if !r.IsValid() {
		return "<no route>"
	}
	switch r.transport {
	case TransportTCP:
		return fmt.Sprintf("tcp:%s#%d", r.addr, r.conn)
	case TransportBLE:
		return "ble:" + r.peripheral
	case TransportUDP:
	}
	return r.addr.String()
}
