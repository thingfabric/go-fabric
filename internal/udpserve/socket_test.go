// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udpserve

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/transport/udp"
)

// sockets opens listeners on one address of an in-memory network.
type sockets struct {
	n *memnet.Network

	mu     sync.Mutex
	addr   *net.UDPAddr
	opened []*udp.Listener
	refuse int
}

func (o *sockets) open() (*udp.Listener, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.refuse > 0 {
		o.refuse--
		return nil, errors.New("no buffer space")
	}
	c, err := o.n.Listen(o.addr)
	if err != nil {
		return nil, err
	}
	o.addr = c.UDPAddr()
	l := udp.NewFromConn(c)
	o.opened = append(o.opened, l)
	return l, nil
}

func (o *sockets) last() *udp.Listener {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.opened[len(o.opened)-1]
}

func (o *sockets) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.opened)
}

// serving is a [Socket] that serves until the test ends, and the payloads it got.
func serving(t *testing.T, o *sockets) (s *Socket, got <-chan string, stop func()) {
	t.Helper()
	l, err := o.open()
	if err != nil {
		t.Fatal(err)
	}
	s = NewSocket(l, Config{Logger: slog.New(slog.DiscardHandler), Role: "test", Open: SameAddress(o.open, udp.Config{})})
	received := make(chan string, 8)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		defer close(done)
		s.Serve(ctx, func(b []byte, _ *net.UDPAddr, _ func()) { received <- string(b) })
	}()
	return s, received, func() {
		cancel()
		_ = s.Close()
		<-done
	}
}

// TestASocketThatFailedIsReplaced: a socket that was closed under its role is
// opened again on its address, and the role sends and receives on the new one
// through the value it holds.
func TestASocketThatFailedIsReplaced(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n := memnet.New(memnet.Options{})
		o := &sockets{n: n, addr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}}
		s, got, stop := serving(t, o)
		defer stop()
		addr := s.LocalAddr().String()
		o.mu.Lock()
		o.refuse = 1
		o.mu.Unlock()
		_ = o.last().Close()
		synctest.Wait()
		if err := s.Err(); !errors.Is(err, udp.ErrReceiveStopped) {
			t.Fatalf("Err while the socket is down = %v, want ErrReceiveStopped", err)
		}
		time.Sleep(ReopenFirst + 2*ReopenFirst)
		synctest.Wait()
		if err := s.Err(); err != nil || o.count() != 2 || s.LocalAddr().String() != addr {
			t.Fatalf("after the pauses: Err %v, %d sockets, at %s, want none, 2, at %s", err, o.count(), s.LocalAddr(), addr)
		}
		peer, err := n.Listen(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = peer.Close() }()
		if _, err := peer.WriteToUDP([]byte("to the role"), s.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		if p := <-got; p != "to the role" {
			t.Errorf("received %q", p)
		}
		if err := s.Send(peer.UDPAddr(), []byte("from the role")); err != nil {
			t.Fatalf("Send on the new socket: %v", err)
		}
	})
}

// TestAClosedSocketStaysClosed: what [Socket.Close] closed is not opened again,
// also when it ends a pause between two listeners.
func TestAClosedSocketStaysClosed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		o := &sockets{n: memnet.New(memnet.Options{}), addr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}}
		s, _, stop := serving(t, o)
		_ = o.last().Close()
		synctest.Wait()
		// Close alone: the loop, which still runs, must not bring it back.
		_ = s.Close()
		time.Sleep(time.Hour)
		synctest.Wait()
		if _, err := o.n.Listen(s.LocalAddr()); err != nil {
			t.Errorf("the address of the closed socket: %v, want it free", err)
		}
		stop()
	})
}

// TestSameAddressKeepsThePort: a kernel socket comes back on the port the operating
// system chose, which the DNS-SD record announces, and a host's opener that offers
// another port is refused.
func TestSameAddressKeepsThePort(t *testing.T) {
	t.Parallel()
	first, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	want := first.LocalAddr().String()
	_ = first.Close()
	again, err := SameAddress(nil, udp.Config{PreferIPv4: true})(first)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.LocalAddr().String(); got != want {
		t.Errorf("opened %s, want %s", got, want)
	}
	other := func() (*udp.Listener, error) { return udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true}) }
	if l, err := SameAddress(other, udp.Config{})(again); !errors.Is(err, errOtherPort) {
		if err == nil {
			_ = l.Close()
		}
		t.Errorf("another port = %v, want it refused", err)
	}
	_ = again.Close()
}
