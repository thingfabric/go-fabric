// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build windows

package udp

import (
	"fmt"
	"net"
	"sync"

	"golang.org/x/net/ipv6"
)

// multicastSender holds the lock of one socket's IPV6_MULTICAST_IF. On
// Windows golang.org/x/net/ipv6 applies no control message — its WriteTo
// drops the ControlMessage (payload_nocmsg.go, whose build constraint
// includes windows) — so the egress interface is socket state, set before
// each write (SetMulticastInterface, implemented on windows by
// sys_windows.go's sockOpts table). Two sends on the socket interleaving
// their set and their write would put a datagram on the other's
// interface; mu serialises them, per socket, so the sends of two
// listeners do not wait for each other.
type multicastSender struct {
	mu sync.Mutex
}

// sendAll writes one datagram to dst on every interface of ifis, each
// leaving on its interface; it returns how many took it and the last
// error. The indexes are checked against one read of the host's interface
// table first: whether the Windows kernel's setsockopt refuses an unknown
// index is not documented in the x/net source, and a datagram sent on the
// default interface while the caller named another would be the silent
// misroute #741 is about. The socket's lock is held for the whole loop —
// one SendMulticast's datagrams go out together — and IPV6_MULTICAST_IF
// is reset to 0, the default interface, afterwards (x/net's
// setMulticastInterface writes index 0 for a nil interface,
// sockopt_posix.go), so no later write inherits the last interface. The
// reset's error is dropped: the datagrams are out, and the listener's
// unicast writes go by the routing table whatever the option holds.
func (s *multicastSender) sendAll(pc *ipv6.PacketConn, ifis []net.Interface, payload []byte, dst *net.UDPAddr) (done int, lastErr error) {
	table, err := net.Interfaces()
	if err != nil {
		return 0, fmt.Errorf("interface table: %w", err)
	}
	known := make(map[int]bool, len(table))
	for _, ifi := range table {
		known[ifi.Index] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range ifis {
		ifi := &ifis[i]
		if !known[ifi.Index] {
			lastErr = fmt.Errorf("udp: interface %d (%s): no such interface on the host", ifi.Index, ifi.Name)
			continue
		}
		if err := pc.SetMulticastInterface(ifi); err != nil {
			lastErr = fmt.Errorf("interface %d (%s): set IPV6_MULTICAST_IF: %w", ifi.Index, ifi.Name, err)
			continue
		}
		if _, err := pc.WriteTo(payload, nil, dst); err != nil {
			lastErr = err
			continue
		}
		done++
	}
	_ = pc.SetMulticastInterface(nil)
	return done, lastErr
}
