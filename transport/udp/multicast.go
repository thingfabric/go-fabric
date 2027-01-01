// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udp

import (
	"errors"
	"fmt"
	"net"

	"golang.org/x/net/ipv6"

	"thingfabric.dev/go-fabric/internal/netiface"
)

// ErrNoMulticastInterface is returned by [Listener.JoinGroup] when not one
// interface accepted the membership.
var ErrNoMulticastInterface = errors.New("udp: no interface joined the multicast group")

// multicastInterfaces lists where a membership is added: on all interfaces of
// the host that can take one. Mirrors matter.js
// NodeJsNetwork.getMembershipMulticastInterfaces for an IPv6 socket that is
// not bound to one interface.
// A nil result says that they could not be listed.
var multicastInterfaces = func() []net.Interface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make([]net.Interface, 0, len(ifaces))
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp != 0 && ifi.Flags&net.FlagMulticast != 0 {
			out = append(out, ifi)
		}
	}
	return out
}

// groupInterfaces are the interfaces group messages run over now: of
// multicastInterfaces those the listener is held to ([Config].Interfaces).
func (l *Listener) groupInterfaces() []net.Interface {
	if l.interfaces == nil {
		return multicastInterfaces()
	}
	return netiface.Select(*l.interfaces, multicastInterfaces())
}

// multicastMember is the optional multicast surface of a socket that is
// no kernel socket — the in-memory socket of fabrictest's network, handed
// in through [NewFromConn]. [Listener.JoinGroup],
// [Listener.LeaveGroup] and [Listener.SendMulticast] delegate to it
// before they demand a *net.UDPConn, so the socket's own model decides
// which groups it holds and who receives what it sends to one, as matter.js
// MockUdpSocket hands the membership to the host's MockNetwork. A datagram
// to a group goes to the network's router for every host that takes its
// destination: MockUdpSocket.send
// (packages/general/src/net/mock/MockUdpSocket.ts:87-97 at 2fc8945be) with
// MockNetwork.shouldReceive (MockNetwork.ts:67-69).
type multicastMember interface {
	JoinGroup(group net.IP) error
	LeaveGroup(group net.IP) error
	SendMulticast(group net.IP, port int, payload []byte) error
}

// JoinGroup makes the listener's socket a member of the IPv6 multicast
// group on every up, multicast-capable interface — with [Config].Interfaces
// on those of them — so group messages sent
// to it on the listener's port arrive through [Listener.Serve]. A failure
// on one interface does not stop the others; the call fails only when the
// socket is a member on no interface. Mirrors matter.js
// NodeJsUdpSocket.addMembership, which adds the membership per interface and
// logs the ones that fail. An interface that comes up later is joined by the
// next JoinGroup of the group or by [Listener.RejoinGroups].
func (l *Listener) JoinGroup(group net.IP) error {
	if err := l.checkGroup(group); err != nil {
		return err
	}
	if mc, ok := l.conn.(multicastMember); ok {
		return mc.JoinGroup(group)
	}
	uc, ok := l.conn.(*net.UDPConn)
	if !ok {
		return fmt.Errorf("%w: %v: not a kernel socket", ErrNoMulticastInterface, group)
	}
	return l.joins.join(ipv6.NewPacketConn(uc), l.logger(), group, l.groupInterfaces())
}

// LeaveGroup drops the membership [Listener.JoinGroup] added, on every
// interface it holds; it fails for a group the socket is no member of. Mirrors
// matter.js NodeJsUdpSocket.dropMembership.
func (l *Listener) LeaveGroup(group net.IP) error {
	if err := l.checkGroup(group); err != nil {
		return err
	}
	if mc, ok := l.conn.(multicastMember); ok {
		return mc.LeaveGroup(group)
	}
	uc, ok := l.conn.(*net.UDPConn)
	if !ok {
		return fmt.Errorf("%w: %v: not a kernel socket", ErrNoMulticastInterface, group)
	}
	return l.joins.leave(ipv6.NewPacketConn(uc), group)
}

// RejoinGroups brings the groups [Listener.JoinGroup] joined up to date with the
// host's interfaces: they are joined on the ones that came up since, and the ones
// that went are forgotten, so that one that comes back is joined anew. The owner
// calls it when the interfaces changed; a membership holds only on the interfaces
// it was added on. It does nothing on a socket with its own multicast model, on
// one without any and after Close.
func (l *Listener) RejoinGroups() {
	uc, ok := l.conn.(*net.UDPConn)
	if !ok || l.isClosed() {
		return
	}
	ifaces := multicastInterfaces()
	if ifaces == nil {
		return // not listed is not gone
	}
	if l.interfaces != nil {
		ifaces = netiface.Select(*l.interfaces, ifaces)
	}
	l.joins.rejoin(ipv6.NewPacketConn(uc), l.logger(), ifaces)
}

// checkGroup refuses what is no IPv6 multicast address, and a closed listener.
func (l *Listener) checkGroup(group net.IP) error {
	if group.To16() == nil || group.To4() != nil || !group.IsMulticast() {
		return fmt.Errorf("udp: %v is not an IPv6 multicast address", group)
	}
	if l.isClosed() {
		return ErrListenerClosed
	}
	return nil
}

// SendMulticast sends one datagram to an IPv6 multicast group on port,
// once on every up, multicast-capable interface — the set [Listener.JoinGroup]
// joins on — choosing each egress interface per datagram
// (multicastSender.sendAll: the IPV6_PKTINFO control message, or
// IPV6_MULTICAST_IF on Windows, which applies no control message, #741). It fails only when no interface took the datagram
// ([ErrNoMulticastInterface]) — matter.js GroupSession.create fails the
// same way when its transports hold no UDP interface for the multicast
// address (packages/protocol/src/session/GroupSession.ts:194-198 at
// 2fc8945be; it throws PairRetransmissionLimitReachedError, "IPv6 interface
// not initialized").
// matter.js sends on one interface — the configured, the observed or the
// default one (packages/nodejs/src/net/NodeJsUdpSocket.ts:298-325); a
// receiver reachable over two interfaces takes the second copy as a
// replay. Returns [ErrPayloadTooLarge] past [MaxDatagramSize] and
// [ErrListenerClosed] after Close. A socket with its own multicast model
// (fabrictest's) takes the datagram after those checks.
func (l *Listener) SendMulticast(group net.IP, port int, payload []byte) error {
	if group.To16() == nil || group.To4() != nil || !group.IsMulticast() {
		return fmt.Errorf("udp: %v is not an IPv6 multicast address", group)
	}
	if len(payload) > MaxDatagramSize {
		return fmt.Errorf("%w: %d bytes", ErrPayloadTooLarge, len(payload))
	}
	if l.isClosed() {
		return ErrListenerClosed
	}
	if mc, ok := l.conn.(multicastMember); ok {
		return mc.SendMulticast(group, port, payload)
	}
	uc, ok := l.conn.(*net.UDPConn)
	if !ok {
		return fmt.Errorf("%w: %v: not a kernel socket", ErrNoMulticastInterface, group)
	}
	done, lastErr := l.mcast.sendAll(ipv6.NewPacketConn(uc), l.groupInterfaces(), payload, &net.UDPAddr{IP: group, Port: port})
	if done == 0 {
		if lastErr == nil {
			return fmt.Errorf("%w: %v", ErrNoMulticastInterface, group)
		}
		return fmt.Errorf("%w: %v: %w", ErrNoMulticastInterface, group, lastErr)
	}
	return nil
}
