// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package memnet is the module's in-memory datagram network: sockets
// addressed like UDP whose datagrams travel over channels, so a reader
// blocks on a channel and nothing else. That makes a read durably
// blocking in a testing/synctest bubble, and a network a test creates is
// its own address space: no datagram of another test can reach it, as a
// kernel socket on a loopback port handed out again can.
//
// A [Conn] is a transport/udp.PacketConn: the production
// transport/udp.Listener serves it (udp.NewFromConn). The network carries
// a datagram from a writer to the addressee's receive queue and nothing
// more; loss, delay,
// duplication, filters, multicast groups and the counting of work in
// flight are the policy of the network's owner, laid over it through
// [Options].Route. fabrictest's site network is that policy for hosts;
// package bridge's tests use the network as it is.
package memnet

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// QueueDepth is a socket's receive queue: a datagram arriving at a full
// queue is dropped, as a kernel socket's full buffer drops it.
const QueueDepth = 1024

// firstPort is the first port the network assigns to a socket opened on
// port 0: the start of the IANA dynamic range, as a kernel's ephemeral
// ports are.
const firstPort = 49152

// Datagram is one datagram on the network.
type Datagram struct {
	// From and To are the sender's and the addressee's address.
	From, To *net.UDPAddr
	// Payload is the datagram; the network hands every reader a copy.
	Payload []byte
}

// Options shapes a [Network]. The zero value delivers every datagram at
// once and runs read deadlines on the system clock.
type Options struct {
	// Route carries every datagram a [Conn] writes. nil delivers it at
	// once ([Network.Deliver]); a policy that drops, delays or fans a
	// datagram out ends in Deliver or [Conn.Enqueue]. Route owns the
	// datagram it is given: its addresses and payload are copies of the
	// writer's. It runs on the writer's goroutine.
	Route func(Datagram)
	// Clock runs the read deadlines ([Conn.SetReadDeadline]); nil is
	// [clock.System], which in a synctest bubble is the bubble's clock.
	Clock clock.Clock
}

// Network is one in-memory network. It is safe for concurrent use.
type Network struct {
	route func(Datagram)
	clk   clock.Clock

	// mu guards conns and next.
	mu    sync.Mutex
	conns map[netip.AddrPort]*Conn
	// next is the next port to assign on each address: assigned ports
	// only rise, so a port is never handed out twice on one network.
	next map[netip.Addr]int
}

// New returns an empty network.
func New(opts Options) *Network {
	n := &Network{route: opts.Route, clk: opts.Clock, conns: make(map[netip.AddrPort]*Conn), next: make(map[netip.Addr]int)}
	if n.clk == nil {
		n.clk = clock.System{}
	}
	if n.route == nil {
		n.route = func(d Datagram) { n.Deliver(d) }
	}
	return n
}

// ErrAddrInUse is returned by [Network.Listen] for an address another
// open socket holds.
var ErrAddrInUse = errors.New("memnet: address in use")

// Listen opens the socket of addr. An address is held by one open socket
// at a time; a socket that closed frees it for the next Listen. Port 0
// assigns the address's next port from 49152 on, one never assigned on
// this network before, so a test that opens a socket per peer never meets
// a former peer's datagrams.
func (n *Network) Listen(addr *net.UDPAddr) (*Conn, error) {
	key, ok := AddrPort(addr)
	if !ok {
		return nil, fmt.Errorf("memnet: %v is not an address", addr)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if key.Port() == 0 {
		host := key.Addr()
		port := max(n.next[host], firstPort)
		for {
			if port > 0xFFFF {
				return nil, fmt.Errorf("memnet: no port left on %v", host)
			}
			if _, taken := n.conns[netip.AddrPortFrom(host, uint16(port))]; !taken { //nolint:gosec // bounded by 0xFFFF above
				break
			}
			port++
		}
		n.next[host] = port + 1
		key = netip.AddrPortFrom(host, uint16(port)) //nolint:gosec // bounded by 0xFFFF above
	}
	if _, taken := n.conns[key]; taken {
		return nil, fmt.Errorf("%w: %v", ErrAddrInUse, key)
	}
	local := &net.UDPAddr{IP: append(net.IP(nil), addr.IP...), Port: int(key.Port()), Zone: addr.Zone}
	c := &Conn{
		net: n, key: key, local: local,
		in: make(chan Datagram, QueueDepth), done: make(chan struct{}), deadlineSet: make(chan struct{}),
	}
	n.conns[key] = c
	return c, nil
}

// Lookup is the open socket of addr, or nil.
func (n *Network) Lookup(addr netip.AddrPort) *Conn {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.conns[addr]
}

// Deliver puts d on the receive queue of the socket open on d.To when d
// arrives, and reports whether it did: no socket there, a closed one or a
// full queue drops d. A multicast d.To has no socket of its own; fanning
// a group datagram out is the policy's ([Conn.Enqueue]).
func (n *Network) Deliver(d Datagram) bool {
	key, ok := AddrPort(d.To)
	if !ok {
		return false
	}
	c := n.Lookup(key)
	if c == nil {
		return false
	}
	return c.Enqueue(d)
}

// Pending is the number of datagrams queued at the network's sockets and
// not yet read.
func (n *Network) Pending() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	total := 0
	for _, c := range n.conns {
		total += len(c.in)
	}
	return total
}

func (n *Network) release(c *Conn) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.conns[c.key] == c {
		delete(n.conns, c.key)
	}
}

// Conn is one socket of a [Network]: a transport/udp.PacketConn.
type Conn struct {
	net   *Network
	key   netip.AddrPort
	local *net.UDPAddr
	in    chan Datagram
	done  chan struct{}
	once  sync.Once

	// mu guards deadline and deadlineSet; deadlineSet is closed and
	// replaced by every SetReadDeadline, so a read that waits re-reads
	// the deadline.
	mu          sync.Mutex
	deadline    time.Time
	deadlineSet chan struct{}
}

// AddrPort is the socket's address as a map key ([AddrPort]).
func (c *Conn) AddrPort() netip.AddrPort { return c.key }

// Enqueue puts d on the socket's receive queue and reports whether it
// did: a closed socket or a full queue drops d.
func (c *Conn) Enqueue(d Datagram) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.in <- d:
		return true
	default:
		return false
	}
}

// ReadFromUDP reads the next datagram. It blocks on the socket's queue,
// its close and its read deadline only.
func (c *Conn) ReadFromUDP(b []byte) (int, *net.UDPAddr, error) {
	for {
		// A closed socket reads nothing, even with datagrams queued.
		if c.Closed() {
			return 0, nil, c.closedErr()
		}
		c.mu.Lock()
		deadline, changed := c.deadline, c.deadlineSet
		c.mu.Unlock()
		var timer clock.Timer
		var expired <-chan time.Time
		if !deadline.IsZero() {
			wait := deadline.Sub(c.net.clk.Now())
			if wait <= 0 {
				return 0, nil, c.timeout()
			}
			timer = c.net.clk.NewTimer(wait)
			expired = timer.C()
		}
		n, from, err := c.wait(b, expired, changed)
		if timer != nil {
			timer.Stop()
		}
		if !errors.Is(err, errDeadlineChanged) {
			return n, from, err
		}
	}
}

// errDeadlineChanged ends one wait of [Conn.ReadFromUDP] whose deadline
// was set again meanwhile; the read waits once more.
var errDeadlineChanged = errors.New("memnet: read deadline changed")

// wait is one wait of [Conn.ReadFromUDP].
func (c *Conn) wait(b []byte, expired <-chan time.Time, changed <-chan struct{}) (int, *net.UDPAddr, error) {
	select {
	case d := <-c.in:
		return copy(b, d.Payload), cloneAddr(d.From), nil
	case <-c.done:
		return 0, nil, c.closedErr()
	case <-expired:
		return 0, nil, c.timeout()
	case <-changed:
		return 0, nil, errDeadlineChanged
	}
}

func (c *Conn) closedErr() error {
	return &net.OpError{Op: "read", Net: "udp", Addr: c.LocalAddr(), Err: net.ErrClosed}
}

func (c *Conn) timeout() error {
	return &net.OpError{Op: "read", Net: "udp", Addr: c.LocalAddr(), Err: os.ErrDeadlineExceeded}
}

// SetReadDeadline sets the time a waiting or later read fails with an
// error that is [os.ErrDeadlineExceeded], on the network's clock; the
// zero time removes it.
func (c *Conn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = t
	close(c.deadlineSet)
	c.deadlineSet = make(chan struct{})
	return nil
}

// WriteToUDP hands a copy of b, addressed to addr, to the network's
// route.
func (c *Conn) WriteToUDP(b []byte, addr *net.UDPAddr) (int, error) {
	if c.Closed() {
		return 0, &net.OpError{Op: "write", Net: "udp", Addr: c.LocalAddr(), Err: net.ErrClosed}
	}
	c.net.route(Datagram{From: cloneAddr(c.local), To: cloneAddr(addr), Payload: append([]byte(nil), b...)})
	return len(b), nil
}

// LocalAddr is the socket's address.
func (c *Conn) LocalAddr() net.Addr { return cloneAddr(c.local) }

// UDPAddr is [Conn.LocalAddr] as the *net.UDPAddr it is.
func (c *Conn) UDPAddr() *net.UDPAddr { return cloneAddr(c.local) }

// Closed reports whether the socket was closed.
func (c *Conn) Closed() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// Close closes the socket and frees its address. A waiting read returns
// net.ErrClosed; closing twice is a no-op.
func (c *Conn) Close() error {
	c.once.Do(func() {
		close(c.done)
		c.net.release(c)
	})
	return nil
}

// AddrPort is addr as a map key: the address without zone, an
// IPv4-mapped address unmapped. ok is false for nil or an address
// without a valid IP.
func AddrPort(addr *net.UDPAddr) (netip.AddrPort, bool) {
	if addr == nil {
		return netip.AddrPort{}, false
	}
	ip, ok := netip.AddrFromSlice(addr.IP)
	if !ok {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(ip.Unmap().WithZone(""), uint16(addr.Port)), true //nolint:gosec // a UDP port
}

func cloneAddr(a *net.UDPAddr) *net.UDPAddr {
	if a == nil {
		return nil
	}
	return &net.UDPAddr{IP: append(net.IP(nil), a.IP...), Port: a.Port, Zone: a.Zone}
}
