// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udp

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
)

// groupSocket is the part of an *ipv6.PacketConn that holds memberships.
type groupSocket interface {
	JoinGroup(ifi *net.Interface, group net.Addr) error
	LeaveGroup(ifi *net.Interface, group net.Addr) error
}

// groupJoins are the multicast memberships of one socket: the interfaces, by
// index, each group is joined on.
type groupJoins struct {
	// mu guards on, and is held across the calls into the socket, so that the
	// record is what the socket holds.
	mu sync.Mutex
	on map[netip.Addr]map[int]bool
}

// join adds the group on the interfaces of ifaces it is not joined on. It fails
// when the group is on no interface then.
func (g *groupJoins) join(s groupSocket, log *slog.Logger, group net.IP, ifaces []net.Interface) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.joinLocked(s, log, groupKey(group), ifaces)
}

func (g *groupJoins) joinLocked(s groupSocket, log *slog.Logger, group netip.Addr, ifaces []net.Interface) error {
	on := g.on[group]
	var lastErr error
	for i := range ifaces {
		ifi := &ifaces[i]
		if on[ifi.Index] {
			continue
		}
		if err := s.JoinGroup(ifi, &net.UDPAddr{IP: group.AsSlice()}); err != nil {
			lastErr = err
			log.Debug("matter.udp.group_join_failed", slog.String("address", group.String()), slog.String("iface", ifi.Name), slog.Any("err", err))
			continue
		}
		if on == nil {
			on = map[int]bool{}
			if g.on == nil {
				g.on = map[netip.Addr]map[int]bool{}
			}
			g.on[group] = on
		}
		on[ifi.Index] = true
	}
	switch {
	case len(on) > 0:
		return nil
	case lastErr == nil:
		return ErrNoMulticastInterface
	default:
		return fmt.Errorf("%w: %v: %w", ErrNoMulticastInterface, group, lastErr)
	}
}

// leave drops the group wherever it is joined. A failure on an interface means
// that the membership there is gone already, with the interface.
func (g *groupJoins) leave(s groupSocket, group net.IP) error {
	key := groupKey(group)
	g.mu.Lock()
	defer g.mu.Unlock()
	on, member := g.on[key]
	if !member {
		return fmt.Errorf("%w: %v: not joined", ErrNoMulticastInterface, group)
	}
	for index := range on {
		_ = s.LeaveGroup(&net.Interface{Index: index}, &net.UDPAddr{IP: group})
	}
	delete(g.on, key)
	return nil
}

// rejoin moves every group onto ifaces, the interfaces there are. What an
// interface that went held is left before it is forgotten: one created again under
// its index would otherwise refuse the join as a second one. A group stays on
// record without an interface, for the next call.
func (g *groupJoins) rejoin(s groupSocket, log *slog.Logger, ifaces []net.Interface) {
	present := make(map[int]bool, len(ifaces))
	for _, ifi := range ifaces {
		present[ifi.Index] = true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for group, on := range g.on {
		for index := range on {
			if !present[index] {
				_ = s.LeaveGroup(&net.Interface{Index: index}, &net.UDPAddr{IP: group.AsSlice()})
				delete(on, index)
			}
		}
		_ = g.joinLocked(s, log, group, ifaces) // logged per interface
	}
}

// groupKey is group, an IPv6 address, as the key of its memberships.
func groupKey(group net.IP) netip.Addr {
	a, _ := netip.AddrFromSlice(group.To16())
	return a
}
