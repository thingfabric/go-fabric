// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package fabrictest

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/internal/udpseam"
	"thingfabric.dev/go-fabric/transport/udp"
)

// The in-memory network: datagrams between the hosts of a site over
// channels, addressed like UDP. Each host the site adds — a device or a
// controller — is given one IPv6 link-local address, fe80::<index>, and
// its socket listens on port [udp.MatterPort] of it. Both ends
// run the production transport/udp.Listener over that socket
// (internal/udpseam), so the bridge and the controller's exchange manager
// see datagrams exactly as a kernel socket delivers them: a lost one is
// gone, a late one is late, a doubled one arrives twice.

// NetOptions shapes the in-memory network's delivery. The zero value
// delivers every datagram once, at once.
type NetOptions struct {
	// Loss is the probability in [0, 1] that a datagram is dropped.
	Loss float64
	// Delay is the time a datagram is in flight, on the site's clock: with
	// a [thingfabric.dev/go-fabric/clock/clocktest.Fake] it arrives when
	// the test advances the clock past it, so an MRP test steps the
	// retransmission it provokes. 0 delivers at once.
	Delay time.Duration
	// Duplicate is the probability in [0, 1] that a delivered datagram is
	// delivered a second time.
	Duplicate float64
	// Seed seeds the draws of Loss and Duplicate; equal seeds drop and
	// double the same datagrams of the same sequence.
	Seed uint64
}

// Datagram is one datagram on the in-memory network, as a [Network.Filter]
// sees it.
type Datagram struct {
	// From and To are the sender's and the addressee's address.
	From, To *net.UDPAddr
	// Payload is the datagram; a filter must not modify it.
	Payload []byte
}

// Network is a site's in-memory network: the policy of a site — delivery
// options, filter, multicast groups, the count of work in flight — over
// the module's in-memory datagram network (internal/memnet), which holds
// the sockets and their receive queues. It is safe for concurrent use.
type Network struct {
	clk  clock.Clock
	core *memnet.Network

	// mu guards filter, opts, rnd and the multicast state.
	mu     sync.Mutex
	opts   NetOptions
	rnd    *rand.Rand
	filter func(Datagram) bool
	// members is the multicast groups each host address holds
	// (multicast.go).
	members     map[netip.Addr]map[netip.Addr]struct{}
	joinError   func(group net.IP) error
	watchers    map[uint64]func(MembershipChange)
	nextWatcher uint64

	// sent counts every datagram handed to the network, delivered or not.
	sent atomic.Uint64
}

func newNetwork(clk clock.Clock, opts NetOptions) *Network {
	n := &Network{
		clk:      clk,
		opts:     opts,
		rnd:      rand.New(rand.NewPCG(opts.Seed, opts.Seed^0x9E3779B97F4A7C15)), //nolint:gosec // a test network's draws, not a secret
		members:  make(map[netip.Addr]map[netip.Addr]struct{}),
		watchers: make(map[uint64]func(MembershipChange)),
	}
	n.core = memnet.New(memnet.Options{Route: n.route, Clock: clk})
	return n
}

// Options are the network's current delivery options.
func (n *Network) Options() NetOptions {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.opts
}

// Set replaces the delivery options from the next datagram on; a datagram
// already waiting out a delay keeps its own. A changed Seed restarts the
// draws.
func (n *Network) Set(opts NetOptions) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if opts.Seed != n.opts.Seed {
		n.rnd = rand.New(rand.NewPCG(opts.Seed, opts.Seed^0x9E3779B97F4A7C15)) //nolint:gosec // as in newNetwork
	}
	n.opts = opts
}

// Filter installs keep, which sees every datagram before the options do
// and drops it by returning false: a test loses one chosen message
// rather than a share of all. nil removes the filter. keep runs on the
// sender's goroutine without the network's lock, so it may call
// [Network.Set], [Network.Options] or Filter; it must not modify the
// datagram's payload.
func (n *Network) Filter(keep func(Datagram) bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.filter = keep
}

// Sent is the number of datagrams handed to the network so far, delivered
// or not.
func (n *Network) Sent() uint64 { return n.sent.Load() }

// hostAddr is the address of host index i.
func hostAddr(i int) *net.UDPAddr {
	var a [16]byte
	a[0], a[1] = 0xfe, 0x80
	a[14], a[15] = byte(i>>8), byte(i) //nolint:gosec // a site has far fewer than 65536 hosts
	return &net.UDPAddr{IP: net.IP(a[:]), Port: udp.MatterPort}
}

// listen opens the socket of addr and returns the production listener
// over it. An address is held by one open socket at a time; a host that
// stopped may listen on its address again.
//
// The socket counts every datagram its listener read as work of g from
// the read until the listener reports it handled (udpseam.Handled,
// internal/inflight UDPDatagrams): a datagram is in the network until it
// is read and in the host's hands until its handler returned, so a site
// never sees it nowhere.
func (n *Network) listen(addr *net.UDPAddr, g *inflight.Group) (*udp.Listener, error) {
	if _, ok := memnet.AddrPort(addr); !ok {
		return nil, fmt.Errorf("fabrictest: %v is not an address of the network", addr)
	}
	c, err := n.core.Listen(addr)
	if errors.Is(err, memnet.ErrAddrInUse) {
		return nil, fmt.Errorf("fabrictest: %v is in use", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("fabrictest: %w", err)
	}
	s := &socket{Conn: c, net: n, group: g}
	l, ok := udpseam.NewListener(s).(*udp.Listener)
	if !ok {
		_ = s.Close()
		return nil, errors.New("fabrictest: transport/udp installed no listener seam")
	}
	return l, nil
}

// send carries one datagram from src to dst.
func (n *Network) send(src, dst *net.UDPAddr, payload []byte) {
	n.route(memnet.Datagram{From: cloneAddr(src), To: cloneAddr(dst), Payload: append([]byte(nil), payload...)})
}

// route is the site's policy for one datagram a socket wrote, installed
// as the core network's route: the filter, then loss, duplication and
// delay ([NetOptions]), then the queue.
func (n *Network) route(md memnet.Datagram) {
	n.sent.Add(1)
	d := Datagram(md)
	// The filter runs outside the lock: one that reads or sets the
	// network's options returns (R2-P6-conc-2520).
	n.mu.Lock()
	filter := n.filter
	n.mu.Unlock()
	keep := filter == nil || filter(d)
	n.mu.Lock()
	opts := n.opts
	lost := keep && opts.Loss > 0 && n.rnd.Float64() < opts.Loss
	twice := keep && !lost && opts.Duplicate > 0 && n.rnd.Float64() < opts.Duplicate
	n.mu.Unlock()
	if !keep || lost {
		return
	}
	copies := 1
	if twice {
		copies = 2
	}
	for range copies {
		if opts.Delay <= 0 {
			n.queue(d)
			continue
		}
		n.clk.AfterFunc(opts.Delay, func() { n.queue(d) })
	}
}

// queue puts d on its addressee's receive queue: the socket open on the
// address when d arrives, so a host that restarted in between receives
// it — for a multicast group the socket on d's port of every host that
// holds the group then (multicast.go). No socket, or a full queue, drops
// it.
func (n *Network) queue(d Datagram) {
	key, ok := memnet.AddrPort(d.To)
	if !ok {
		return
	}
	if key.Addr().IsMulticast() {
		for _, c := range n.memberSockets(key.Addr(), key.Port()) {
			c.Enqueue(memnet.Datagram(d))
		}
		return
	}
	n.core.Deliver(memnet.Datagram(d))
}

// pending is the number of datagrams queued at a socket and not yet read:
// what [Site.Settle] waits for. A datagram waiting out a delay is not
// pending — it waits for the clock, which a quiet site moves.
func (n *Network) pending() int { return n.core.Pending() }

// socket is one host's end of the network: the core's socket, which the
// listener reads and writes (its writes go through [Network.route]), with
// the site's count of work in flight and the multicast surface.
type socket struct {
	*memnet.Conn
	net *Network
	// group counts the datagrams read and not yet handled.
	group *inflight.Group
}

func (s *socket) ReadFromUDP(b []byte) (int, *net.UDPAddr, error) {
	n, from, err := s.Conn.ReadFromUDP(b)
	if err == nil {
		// From here the datagram is the host's work, no longer the
		// network's (pending); the instant between the receive and the
		// count is the settle period's to cover.
		s.group.Enter(inflight.UDPDatagrams)
	}
	return n, from, err
}

// Handled implements udpseam.Handled: the listener finished with one
// datagram this socket handed it.
func (s *socket) Handled() { s.group.Leave(inflight.UDPDatagrams) }

func cloneAddr(a *net.UDPAddr) *net.UDPAddr {
	if a == nil {
		return nil
	}
	return &net.UDPAddr{IP: append(net.IP(nil), a.IP...), Port: a.Port, Zone: a.Zone}
}
