// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

//go:build windows

package mdns

import (
	"fmt"
	"net"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"thingfabric.dev/go-fabric/clock"
)

// ifaceIO names the interface of a datagram on Windows, where
// golang.org/x/net applies no control message (#744): the unexported
// setControlMessage behind SetControlMessage returns errNotImplemented
// (ipv4/control_windows.go:9-11, ipv6/control_windows.go:9-11 at v0.63.0),
// ReadFrom returns no control message and WriteTo drops the one it is given
// (ipv4/payload_nocmsg.go lines 15-23 and 31-39, ipv6/payload_nocmsg.go lines
// 15-23 and 30-38, whose build constraint, line 5, excludes the cmsg platforms and
// not windows).
//
// The receiving interface is judged from the datagram's source
// ([interfaceOfSource], as matter.js judges it on every platform for a
// socket not created on one interface — its onData takes only address and
// port from dgram's RemoteInfo, NodeJsUdpSocket.ts:226-227 at effbe2151).
// The egress interface of a
// multicast is socket state, IP_MULTICAST_IF / IPV6_MULTICAST_IF
// (SetMulticastInterface, in the sockOpts table of x/net's
// ipv4/sys_windows.go and ipv6/sys_windows.go), set before each write
// under a lock held only around the pair, as transport/udp's sender does
// (#741): two sends interleaving their set and their write would put a
// datagram on the other's interface. One lock per socket, so the IPv4
// and IPv6 sends do not wait for each other.
type ifaceIO struct {
	mu4, mu6 sync.Mutex

	// tableMu guards the interface table the receive side judges sources
	// against, read at most once per [ifaceTableTTL]: listing the
	// interfaces and their addresses costs one GetAdaptersAddresses call
	// per interface and one more for the list, too much for every
	// datagram on a busy link. matter.js caches its per-source answer
	// for five minutes (NodeJsNetwork.ts:131-136 at effbe2151).
	tableMu sync.Mutex
	table   []ifaceNets
	taken   time.Time
	read    bool
}

// ifaceTableTTL bounds how long an interface's new address or a new
// interface goes unseen by the receive side.
const ifaceTableTTL = 5 * time.Second

// reportInterface4 / reportInterface6 do nothing on Windows: no control
// message reports the receiving interface there, and asking for one
// fails — which closed both responder sockets before #744.
func reportInterface4(*ipv4.PacketConn) error { return nil }

func reportInterface6(*ipv6.PacketConn) error { return nil }

// receivedOn is the interface a datagram from src arrived on, judged from
// src against the host's interface table; 0 when src names none.
func (io *ifaceIO) receivedOn(_ int, src net.Addr, clk clock.Clock) int {
	ua, ok := src.(*net.UDPAddr)
	if !ok {
		return 0
	}
	return interfaceOfSource(ua, io.interfaces(clk))
}

// interfaces is the host's interface table, read again once it is older
// than [ifaceTableTTL]. A failed read keeps the last table and is tried
// again on the next datagram.
func (io *ifaceIO) interfaces(clk clock.Clock) []ifaceNets {
	io.tableMu.Lock()
	defer io.tableMu.Unlock()
	if io.read && clock.Since(clk, io.taken) < ifaceTableTTL {
		return io.table
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return io.table
	}
	table := make([]ifaceNets, 0, len(ifaces))
	for _, ifi := range ifaces {
		e := ifaceNets{index: ifi.Index, name: ifi.Name}
		if addrs, err := ifi.Addrs(); err == nil {
			for _, a := range addrs {
				if ipn, ok := a.(*net.IPNet); ok {
					e.nets = append(e.nets, ipn)
				}
			}
		}
		table = append(table, e)
	}
	io.table, io.taken, io.read = table, clk.Now(), true
	return table
}

// multicast4 / multicast6 send pkt to the mDNS group on the interface
// ifIndex. The index is checked against the host's interface table first:
// whether Windows' setsockopt refuses an index that names no interface is
// not in the x/net source, and a datagram sent on another interface than
// the one named is the silent misroute #744 is about. No reset follows the
// write: every multicast write of the socket sets its own interface under
// the lock, and a unicast write goes by the routing table whatever the
// option holds.
func (io *ifaceIO) multicast4(pc *ipv4.PacketConn, pkt []byte, ifIndex int) error {
	ifi, err := net.InterfaceByIndex(ifIndex)
	if err != nil {
		return fmt.Errorf("interface %d: %w", ifIndex, err)
	}
	io.mu4.Lock()
	defer io.mu4.Unlock()
	if err := pc.SetMulticastInterface(ifi); err != nil {
		return fmt.Errorf("set IP_MULTICAST_IF: %w", err)
	}
	_, err = pc.WriteTo(pkt, nil, mdnsGroup4)
	return err
}

func (io *ifaceIO) multicast6(pc *ipv6.PacketConn, pkt []byte, ifIndex int) error {
	ifi, err := net.InterfaceByIndex(ifIndex)
	if err != nil {
		return fmt.Errorf("interface %d: %w", ifIndex, err)
	}
	io.mu6.Lock()
	defer io.mu6.Unlock()
	if err := pc.SetMulticastInterface(ifi); err != nil {
		return fmt.Errorf("set IPV6_MULTICAST_IF: %w", err)
	}
	_, err = pc.WriteTo(pkt, nil, mdnsGroup6)
	return err
}

// unicast4 / unicast6 send pkt to dst, a query's source. No option names
// a unicast's egress interface: the routing table chooses it, and a
// link-local IPv6 source carries its interface as its zone from the read
// (net's sockaddr conversion, udpsock_posix.go), so the answer leaves on
// the link the query came from.
func (*ifaceIO) unicast4(pc *ipv4.PacketConn, pkt []byte, _ int, dst *net.UDPAddr) error {
	_, err := pc.WriteTo(pkt, nil, dst)
	return err
}

func (*ifaceIO) unicast6(pc *ipv6.PacketConn, pkt []byte, _ int, dst *net.UDPAddr) error {
	_, err := pc.WriteTo(pkt, nil, dst)
	return err
}
