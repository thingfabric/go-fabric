// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/transport/udp"
)

// breakableSocket is a socket of an in-memory network whose reads fail for good
// once broken, as a kernel socket's do that lost its descriptor. It holds group
// memberships by itself.
type breakableSocket struct {
	*memnet.Conn
	broken atomic.Bool
	reads  atomic.Int32

	mu     sync.Mutex
	groups []string
}

func (s *breakableSocket) ReadFromUDP(p []byte) (int, *net.UDPAddr, error) {
	n, src, err := s.Conn.ReadFromUDP(p)
	if s.broken.Load() {
		return 0, nil, syscall.EBADF
	}
	if err == nil {
		s.reads.Add(1)
	}
	return n, src, err
}

func (s *breakableSocket) breakDown() {
	s.broken.Store(true)
	_ = s.Close()
}

func (s *breakableSocket) JoinGroup(group net.IP) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.groups = append(s.groups, group.String())
	return nil
}
func (s *breakableSocket) LeaveGroup(net.IP) error                 { return nil }
func (s *breakableSocket) SendMulticast(net.IP, int, []byte) error { return nil }

func (s *breakableSocket) joined() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.groups)
}

// breakableSockets opens the sockets of one bridge on n, all on the address the
// first was given; refuse makes the next opens fail.
type breakableSockets struct {
	n *memnet.Network

	mu     sync.Mutex
	opened []*breakableSocket
	refuse int
	tries  int
}

func (o *breakableSockets) open() (*udp.Listener, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tries++
	if o.refuse > 0 {
		o.refuse--
		return nil, errors.New("no buffer space")
	}
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	if len(o.opened) > 0 {
		addr = o.opened[0].UDPAddr()
	}
	c, err := o.n.Listen(addr)
	if err != nil {
		return nil, err
	}
	s := &breakableSocket{Conn: c}
	o.opened = append(o.opened, s)
	return udp.NewFromConn(s), nil
}

func (o *breakableSockets) last() *breakableSocket {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.opened[len(o.opened)-1]
}

// counts is how often a socket was asked for and how many were opened.
func (o *breakableSockets) counts() (tries, opened int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.tries, len(o.opened)
}

// refuseNext makes the next n opens fail.
func (o *breakableSockets) refuseNext(n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.refuse = n
}

// startOnBreakable starts a bridge on the sockets of o.
func startOnBreakable(t *testing.T, o *breakableSockets, adv mdns.Advertiser) *Bridge {
	t.Helper()
	return startOn(t, o.n, wbEmptySnapshotter, adv, Config{Version: versiontest.Profile()}, func(b *Bridge) {
		b.AttachGroupMessaging(&settableGroupPort{addresses: []net.IP{net.ParseIP("ff35:40:fd00::100:1")}})
		b.cfg.OpenListener = o.open
	})
}

// probed is the health probe's verdict of b now.
func probed(t *testing.T, b *Bridge) HealthSample {
	t.Helper()
	tr := &recordingTracker{}
	probe(t.Context(), b, tr)
	return tr.snapshot()[0]
}

// TestABrokenOperationalSocketIsReopened: when the socket's reads fail for good,
// the node says that it is not healthy and opens its address again, after a pause
// that grows while that fails. The new socket receives and holds the groups.
func TestABrokenOperationalSocketIsReopened(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		o := &breakableSockets{n: newTestNet()}
		b := startOnBreakable(t, o, mdns.NewNoop())
		if s := probed(t, b); !s.Healthy {
			t.Fatalf("the verdict of a serving node = %+v", s)
		}
		addr := b.LocalAddr()
		o.refuseNext(2)
		o.last().breakDown()
		synctest.Wait()
		if s := probed(t, b); s.Healthy || !strings.Contains(s.Note, syscall.EBADF.Error()) {
			t.Fatalf("the verdict while nothing is received = %+v, want unhealthy with the read error", s)
		}
		time.Sleep(udpReopenFirst + 2*udpReopenFirst)
		synctest.Wait()
		if tries, _ := o.counts(); tries != 3 || probed(t, b).Healthy {
			t.Fatalf("after the first two pauses: %d opens, verdict %+v, want 3 and unhealthy", tries, probed(t, b))
		}
		time.Sleep(4 * udpReopenFirst)
		synctest.Wait()
		if _, opened := o.counts(); opened != 2 {
			t.Fatalf("%d sockets opened, want 2", opened)
		}
		if s := probed(t, b); !s.Healthy || b.LocalAddr() != addr {
			t.Fatalf("the verdict on the new socket = %+v at %s, want healthy at %s", s, b.LocalAddr(), addr)
		}
		if got := o.last().joined(); len(got) != 1 {
			t.Errorf("the new socket joined %v, want the one group", got)
		}
		if _, err := memPeer(t, o.n).WriteToUDP([]byte{0, 0, 0, 0}, o.last().UDPAddr()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := o.last().reads.Load(); got != 1 {
			t.Errorf("the new socket received %d datagrams, want 1", got)
		}
	})
}

// TestASocketThatKeepsBreakingIsReopenedLessOften: a socket that fails again right
// after it was opened is not opened in a tight loop.
func TestASocketThatKeepsBreakingIsReopenedLessOften(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		o := &breakableSockets{n: newTestNet()}
		_ = startOnBreakable(t, o, mdns.NewNoop())
		const span = 10 * time.Minute
		for end := time.Now().Add(span); time.Now().Before(end); time.Sleep(time.Second) {
			synctest.Wait()
			if !o.last().broken.Load() {
				o.last().breakDown()
			}
		}
		_, opened := o.counts()
		if most := int(span/udpReopenMost) + 8; opened < 3 || opened > most {
			t.Errorf("%d sockets opened in %s, want 3 to %d", opened, span, most)
		}
	})
}

// TestStopEndsTheReopening: a stopped bridge opens no socket any more.
func TestStopEndsTheReopening(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		o := &breakableSockets{n: newTestNet()}
		b := startOnBreakable(t, o, mdns.NewNoop())
		o.last().breakDown()
		synctest.Wait()
		if err := b.Stop(t.Context()); err != nil {
			t.Fatalf("Stop while the socket is down: %v", err)
		}
		time.Sleep(time.Hour)
		if tries, _ := o.counts(); tries != 1 {
			t.Errorf("%d opens, want the one of Start", tries)
		}
		if s := probed(t, b); s.Healthy {
			t.Errorf("the verdict of a stopped bridge = %+v", s)
		}
	})
}

// TestReopenKeepsTheBoundPort: without a host's opener the kernel socket comes back
// on the port the operating system chose, which the DNS-SD records announce.
func TestReopenKeepsTheBoundPort(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	first, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	want := first.LocalAddr().String()
	_ = first.Close()
	b.cfg.PreferIPv4 = true
	again, err := b.openUDPAgain(first)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if got := again.LocalAddr().String(); got != want {
		t.Errorf("opened %s, want %s", got, want)
	}
}

// deafAdvertiser is an advertiser whose receive loop gave up.
type deafAdvertiser struct {
	*mdns.Noop
	err error
}

func (a *deafAdvertiser) Err() error { return a.err }

// TestAFailedAdvertiserIsNotHealthy: a node no controller finds by name is not
// healthy, and is again once the advertiser answers.
func TestAFailedAdvertiserIsNotHealthy(t *testing.T) {
	t.Parallel()
	adv := &deafAdvertiser{Noop: mdns.NewNoop(), err: fmt.Errorf("%w (v6): broken", mdns.ErrReceiveStopped)}
	b := startOnBreakable(t, &breakableSockets{n: newTestNet()}, adv)
	if s := probed(t, b); s.Healthy || !strings.Contains(s.Note, mdns.ErrReceiveStopped.Error()) {
		t.Errorf("the verdict with a failed advertiser = %+v, want unhealthy with its error", s)
	}
	adv.err = nil
	if s := probed(t, b); !s.Healthy {
		t.Errorf("the verdict once the advertiser answers = %+v", s)
	}
}
