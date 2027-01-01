// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"

	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/udperr"
	"thingfabric.dev/go-fabric/transport/udp"
)

// groupSocket is the transport group messages leave through: a socket that only
// sends, so a failure shows at a send. One that is gone is opened again then, and
// the message goes out on the new one.
type groupSocket struct {
	open func() (*udp.Listener, error)

	// mu guards the fields below.
	mu      sync.Mutex
	current *udp.Listener
	closed  bool
}

var _ groups.MulticastTransport = (*groupSocket)(nil)

// SendMulticast implements [groups.MulticastTransport].
func (s *groupSocket) SendMulticast(group net.IP, port int, payload []byte) error {
	s.mu.Lock()
	l := s.current
	s.mu.Unlock()
	err := l.SendMulticast(group, port, payload)
	if err == nil || !udperr.Gone(err) {
		return err
	}
	next, openErr := s.replace(l)
	if openErr != nil {
		return errors.Join(err, openErr)
	}
	return next.SendMulticast(group, port, payload)
}

// replace returns the socket to use in the place of failed, which is gone: a new
// one, or the one another send has opened meanwhile.
func (s *groupSocket) replace(failed *udp.Listener) (*udp.Listener, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, udp.ErrListenerClosed
	}
	if s.current != failed {
		return s.current, nil
	}
	next, err := s.open()
	if err != nil {
		return nil, err
	}
	_ = failed.Close()
	s.current = next
	return next, nil
}

// Close closes the socket for good.
func (s *groupSocket) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return s.current.Close()
}

// groupSendAddr is the bind address of the socket group messages are sent
// from: any IPv6 address, an ephemeral port. Group messages are IPv6
// multicast and carry no answer, so the source port is nobody's concern.
const groupSendAddr = "[::]:0"

// startGroupSender opens the socket the node's group messages leave
// through and hands it to the group state, so [Node.Groups]'s
// [groups.Manager.Sender] can send — the UDP interface matter.js
// GroupSession.create opens its channel on (packages/protocol/src/session/
// GroupSession.ts:194-204 at 2fc8945be). matter.js sends from its
// operational socket; the bridge keeps that socket to itself, so the node
// sends from one of its own. Without IPv6 no socket opens, and Sender
// answers groups.ErrNoInterface. The failure is logged; it is returned for
// [Node.Start]'s [ErrStartIncomplete] only when the served topology
// assembles a Groups server, whose group commands then reach no group.
// Called by Start with the lifecycle slot held, after the bridge started.
func (n *Node) startGroupSender() error {
	addr := groupSendAddr
	if n.groupSendAddr != "" {
		addr = n.groupSendAddr
	}
	open := func() (*udp.Listener, error) { return udp.New(udp.Config{LocalAddr: addr, Logger: n.logger}) }
	l, err := open()
	if err != nil {
		n.logger.Warn("matter.groups.send_socket", slog.Any("err", err))
		if !n.servesGroups() {
			return nil
		}
		return fmt.Errorf("node: the group send socket, with a Groups server assembled: %w", err)
	}
	n.groupTx = &groupSocket{open: open, current: l}
	n.groups.SetTransport(n.groupTx)
	return nil
}

// servesGroups reports whether the topology the bridge serves assembles a
// Groups server on any endpoint.
func (n *Node) servesGroups() bool {
	topo := n.br.Topology()
	if topo == nil {
		return false
	}
	for _, ep := range topo.Endpoints {
		for _, srv := range endpoint.ClusterServers(ep) {
			if srv != nil && srv.MatterDescribe().ID == groupsdef.ClusterID {
				return true
			}
		}
	}
	return false
}

// stopGroupSender detaches and closes the group send socket. Called by
// Stop with the lifecycle slot held.
func (n *Node) stopGroupSender() {
	if n.groupTx == nil {
		return
	}
	n.groups.SetTransport(nil)
	_ = n.groupTx.Close()
	n.groupTx = nil
}
