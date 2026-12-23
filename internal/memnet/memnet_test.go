// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package memnet_test

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/transport/udp"
)

var _ udp.PacketConn = (*memnet.Conn)(nil)

var loopback = net.IPv4(127, 0, 0, 1)

func listen(t *testing.T, n *memnet.Network, addr *net.UDPAddr) *memnet.Conn {
	t.Helper()
	c, err := n.Listen(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestRoundTrip: a datagram written to an open socket's address is read
// there as a copy, with the writer's address as its source.
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	n := memnet.New(memnet.Options{})
	a := listen(t, n, &net.UDPAddr{IP: loopback})
	b := listen(t, n, &net.UDPAddr{IP: loopback})
	payload := []byte("hello")
	if got, err := a.WriteToUDP(payload, b.UDPAddr()); err != nil || got != len(payload) {
		t.Fatalf("WriteToUDP = %d, %v", got, err)
	}
	payload[0] = 'X'
	if got := n.Pending(); got != 1 {
		t.Fatalf("Pending = %d, want 1", got)
	}
	buf := make([]byte, 16)
	got, from, err := b.ReadFromUDP(buf)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf[:got]) != "hello" {
		t.Fatalf("read %q, want the payload as written", buf[:got])
	}
	if from.String() != a.LocalAddr().String() {
		t.Fatalf("from %v, want %v", from, a.LocalAddr())
	}
	if a.AddrPort() == b.AddrPort() || n.Lookup(b.AddrPort()) != b {
		t.Fatal("Lookup does not find the socket of its address")
	}
}

// TestPortsAreNeverReused: port 0 assigns a fresh port, also after the
// socket that held one closed, and two networks share nothing.
func TestPortsAreNeverReused(t *testing.T) {
	t.Parallel()
	n := memnet.New(memnet.Options{})
	first := listen(t, n, &net.UDPAddr{IP: loopback})
	if first.UDPAddr().Port != 49152 {
		t.Fatalf("first port %d, want 49152", first.UDPAddr().Port)
	}
	_ = first.Close()
	second := listen(t, n, &net.UDPAddr{IP: loopback})
	if second.UDPAddr().Port == first.UDPAddr().Port {
		t.Fatalf("port %d handed out twice", second.UDPAddr().Port)
	}
	// An explicitly taken port is skipped by the assignment.
	listen(t, n, &net.UDPAddr{IP: loopback, Port: second.UDPAddr().Port + 1})
	third := listen(t, n, &net.UDPAddr{IP: loopback})
	if third.UDPAddr().Port != second.UDPAddr().Port+2 {
		t.Fatalf("port %d, want the next free one %d", third.UDPAddr().Port, second.UDPAddr().Port+2)
	}
	if _, err := n.Listen(third.UDPAddr()); !errors.Is(err, memnet.ErrAddrInUse) {
		t.Fatalf("second Listen on a held address: %v, want ErrAddrInUse", err)
	}
	other := memnet.New(memnet.Options{})
	if _, err := first.WriteToUDP([]byte("x"), second.UDPAddr()); err == nil {
		t.Fatal("a closed socket wrote")
	}
	c := listen(t, other, second.UDPAddr())
	if _, err := second.WriteToUDP([]byte("x"), c.UDPAddr()); err != nil {
		t.Fatal(err)
	}
	if other.Pending() != 0 {
		t.Fatal("a datagram crossed from one network to another")
	}
}

// TestPortsRunOut: the assignment ends at port 65535.
func TestPortsRunOut(t *testing.T) {
	t.Parallel()
	n := memnet.New(memnet.Options{})
	listen(t, n, &net.UDPAddr{IP: loopback, Port: 49152})
	for p := 49153; p <= 0xFFFF; p++ {
		listen(t, n, &net.UDPAddr{IP: loopback, Port: p})
	}
	if _, err := n.Listen(&net.UDPAddr{IP: loopback}); err == nil {
		t.Fatal("a port assigned beyond 65535")
	}
}

// TestDeliverDrops: no socket, a closed one, a full queue and an invalid
// address each drop a datagram.
func TestDeliverDrops(t *testing.T) {
	t.Parallel()
	n := memnet.New(memnet.Options{})
	if n.Deliver(memnet.Datagram{To: nil}) {
		t.Fatal("delivered to no address")
	}
	if n.Deliver(memnet.Datagram{To: &net.UDPAddr{IP: loopback, Port: 1}}) {
		t.Fatal("delivered with no socket open")
	}
	if _, err := n.Listen(&net.UDPAddr{}); err == nil {
		t.Fatal("listened on an address without an IP")
	}
	c := listen(t, n, &net.UDPAddr{IP: loopback})
	if !c.Enqueue(memnet.Datagram{}) {
		t.Fatal("dropped on an empty queue")
	}
	if _, from, err := c.ReadFromUDP(nil); err != nil || from != nil {
		t.Fatalf("read of a datagram without sender: %v, %v", from, err)
	}
	for range memnet.QueueDepth {
		if !c.Enqueue(memnet.Datagram{}) {
			t.Fatal("dropped below the queue depth")
		}
	}
	if c.Enqueue(memnet.Datagram{}) {
		t.Fatal("queued past the queue depth")
	}
	_ = c.Close()
	_ = c.Close()
	if !c.Closed() || c.Enqueue(memnet.Datagram{}) {
		t.Fatal("a closed socket queued")
	}
	if _, _, err := c.ReadFromUDP(nil); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("read on a closed socket: %v, want net.ErrClosed", err)
	}
	if n.Lookup(c.AddrPort()) != nil {
		t.Fatal("a closed socket still holds its address")
	}
}

// TestRoute: a route sees every written datagram and decides its
// delivery.
func TestRoute(t *testing.T) {
	t.Parallel()
	var seen []memnet.Datagram
	var n *memnet.Network
	n = memnet.New(memnet.Options{Route: func(d memnet.Datagram) {
		seen = append(seen, d)
		if string(d.Payload) != "drop" {
			n.Deliver(d)
		}
	}})
	a := listen(t, n, &net.UDPAddr{IP: loopback})
	for _, p := range []string{"drop", "keep"} {
		if _, err := a.WriteToUDP([]byte(p), a.UDPAddr()); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 2 || n.Pending() != 1 {
		t.Fatalf("route saw %d, %d pending; want 2 and 1", len(seen), n.Pending())
	}
}

// TestReadDeadline: a deadline ends a waiting read with
// os.ErrDeadlineExceeded on the bubble's clock, a deadline set while a
// read waits applies to it, and the zero time removes it.
func TestReadDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n := memnet.New(memnet.Options{})
		c := listen(t, n, &net.UDPAddr{IP: loopback})
		start := time.Now()
		_ = c.SetReadDeadline(start.Add(time.Second))
		_, _, err := c.ReadFromUDP(nil)
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("read past its deadline: %v", err)
		}
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("%v is no timeout", err)
		}
		if got := time.Since(start); got != time.Second {
			t.Fatalf("deadline fired after %v, want 1s", got)
		}
		if _, _, err := c.ReadFromUDP(nil); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("read with a passed deadline: %v", err)
		}

		_ = c.SetReadDeadline(time.Time{})
		got := make(chan error, 1)
		go func() {
			_, _, err := c.ReadFromUDP(make([]byte, 4))
			got <- err
		}()
		synctest.Wait()
		_ = c.SetReadDeadline(time.Now().Add(time.Minute))
		synctest.Wait()
		_ = c.SetReadDeadline(time.Time{})
		time.Sleep(time.Hour)
		synctest.Wait()
		select {
		case err := <-got:
			t.Fatalf("read without a deadline returned %v", err)
		default:
		}
		if _, err := c.WriteToUDP([]byte("x"), c.UDPAddr()); err != nil {
			t.Fatal(err)
		}
		if err := <-got; err != nil {
			t.Fatal(err)
		}
	})
}

// TestAddrPort: the key drops the zone and unmaps an IPv4-mapped address.
func TestAddrPort(t *testing.T) {
	t.Parallel()
	if _, ok := memnet.AddrPort(nil); ok {
		t.Fatal("nil has a key")
	}
	k, ok := memnet.AddrPort(&net.UDPAddr{IP: net.ParseIP("::ffff:127.0.0.1"), Port: 5540, Zone: "lo0"})
	if !ok || k != netip.MustParseAddrPort("127.0.0.1:5540") {
		t.Fatalf("key %v, %v", k, ok)
	}
}

// TestCloseEndsAWaitingRead: a read waiting on an empty queue returns
// net.ErrClosed once the socket closes.
func TestCloseEndsAWaitingRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := listen(t, memnet.New(memnet.Options{}), &net.UDPAddr{IP: loopback})
		got := make(chan error, 1)
		go func() {
			_, _, err := c.ReadFromUDP(nil)
			got <- err
		}()
		synctest.Wait()
		_ = c.Close()
		if err := <-got; !errors.Is(err, net.ErrClosed) {
			t.Fatalf("waiting read after Close: %v, want net.ErrClosed", err)
		}
	})
}
