// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

// A port of matter.js packages/protocol/test/protocol/TcpSessionBindingTest.ts
// at 2fc8945be: sessions bound to TCP connections (ExchangeManager.ts:674-787)
// — a dropped connection evicts its sessions, a connection outlives a
// session while another uses it and closes with its last, the transport of
// a session. A fake Channel stands in for TcpChannel. The TCP session
// selection cases are client/peer's (TestPeerTCPSessionSelectionParity).
// Not here: the two cases on the origin of the log lines a drop produces
// and the three that test the mock transport itself.

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// fakeChannel is a connected TCP channel to remote.
type fakeChannel struct {
	remote *net.TCPAddr
	mu     sync.Mutex
	sent   [][]byte
	closed chan struct{}
	once   sync.Once
}

func newFakeChannel(port int) *fakeChannel {
	return &fakeChannel{remote: &net.TCPAddr{IP: net.ParseIP("fd00::9"), Port: port}, closed: make(chan struct{})}
}

func (c *fakeChannel) Send(msg []byte) error {
	select {
	case <-c.closed:
		return errors.New("closed")
	default:
	}
	c.mu.Lock()
	c.sent = append(c.sent, msg)
	c.mu.Unlock()
	return nil
}
func (c *fakeChannel) Transport() route.Transport  { return route.TransportTCP }
func (c *fakeChannel) Reliable() bool              { return true }
func (c *fakeChannel) MaxMessageSize() int         { return 64000 }
func (c *fakeChannel) Remote() net.Addr            { return c.remote }
func (c *fakeChannel) Close(context.Context) error { c.once.Do(func() { close(c.closed) }); return nil }
func (c *fakeChannel) Closed() <-chan struct{}     { return c.closed }
func (c *fakeChannel) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

// attach attaches ch to m and returns its route.
func attach(t *testing.T, m *Manager, ch Channel) route.Route {
	t.Helper()
	r, err := m.AttachChannel(ch)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// sessionOn registers a secure session with id on ch.
func sessionOn(t *testing.T, m *Manager, id uint16, ch Channel) *Session {
	t.Helper()
	s, err := m.NewSecureSession(SecureSessionConfig{
		ID: datatype.SessionID(id), Route: attach(t, m, ch), FabricIndex: 1,
		Channel:        channel.Config{EncryptKey: keyI2R, DecryptKey: keyR2I, LocalNodeID: 0x1111, PeerNodeID: 0x2222, PeerSessionID: datatype.SessionID(0x7000 + id)},
		PeerParameters: PeerParameters(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func bindingManager(t *testing.T) *Manager {
	t.Helper()
	m, err := NewManager(&mxConn{sent: make(chan struct{}, 64)}, Config{Version: versiontest.Profile(), Clock: newFakeClock()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	return m
}

// eventuallyClosed waits for the session to close (the eviction runs on
// the manager's goroutine).
func eventuallyClosed(t *testing.T, s *Session) {
	t.Helper()
	<-s.Closing()
}

func TestTCPSessionBindingParity(t *testing.T) {
	t.Parallel()
	t.Run("Connection drop evicts sessions", func(t *testing.T) {
		t.Parallel()
		t.Run("finds sessions by channel identity", func(t *testing.T) {
			m := bindingManager(t)
			ch := newFakeChannel(5540)
			s := sessionOn(t, m, 1, ch)
			if s.channel != ch || s.Transport() != route.TransportTCP {
				t.Error("the session is not bound to its connection")
			}
		})
		t.Run("sessions on different connections are distinguishable", func(t *testing.T) {
			m := bindingManager(t)
			a, b := newFakeChannel(5540), newFakeChannel(5541)
			sa, sb := sessionOn(t, m, 1, a), sessionOn(t, m, 2, b)
			if sa.channel == sb.channel || sa.Route() == sb.Route() {
				t.Error("two connections, one binding")
			}
		})
		t.Run("session force-close marks session as closing", func(t *testing.T) {
			m := bindingManager(t)
			s := sessionOn(t, m, 1, newFakeChannel(5540))
			s.closeWith(ErrTransportClosed)
			if !s.IsClosed() {
				t.Error("not closing")
			}
		})
		t.Run("exchange can be closed with error", func(t *testing.T) {
			m := bindingManager(t)
			s := sessionOn(t, m, 1, newFakeChannel(5540))
			x, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
			if err != nil {
				t.Fatal(err)
			}
			x.Abort(ErrTransportClosed)
			<-x.Done()
		})
	})
	t.Run("the manager's own reaction to a dropped connection", func(t *testing.T) {
		t.Parallel()
		t.Run("closes the sessions bound to the connection that dropped", func(t *testing.T) {
			m := bindingManager(t)
			ch := newFakeChannel(5540)
			s1, s2 := sessionOn(t, m, 1, ch), sessionOn(t, m, 2, ch)
			_ = ch.Close(context.Background())
			eventuallyClosed(t, s1)
			eventuallyClosed(t, s2)
		})
		t.Run("leaves a session on another connection alone", func(t *testing.T) {
			m := bindingManager(t)
			a, b := newFakeChannel(5540), newFakeChannel(5541)
			sa, sb := sessionOn(t, m, 1, a), sessionOn(t, m, 2, b)
			_ = a.Close(context.Background())
			eventuallyClosed(t, sa)
			if sb.IsClosed() || b.isClosed() {
				t.Error("the other connection's session closed")
			}
		})
		t.Run("gives the closed exchange a cause that claims nothing about the peer", func(t *testing.T) {
			m := bindingManager(t)
			ch := newFakeChannel(5540)
			s := sessionOn(t, m, 1, ch)
			x, err := m.Initiate(s, imProtocolID, Options{})
			if err != nil {
				t.Fatal(err)
			}
			_ = ch.Close(context.Background())
			<-x.Done()
			x.mu.Lock()
			cause := x.closeCause
			x.mu.Unlock()
			if !errors.Is(cause, ErrTransportClosed) || s.IsPeerLost() {
				t.Errorf("cause %v, peer lost %v", cause, s.IsPeerLost())
			}
		})
	})
	t.Run("TCP connection lifecycle", func(t *testing.T) {
		t.Parallel()
		t.Run("TCP connection is NOT closed by MessageChannel.close()", func(t *testing.T) {
			// A session closing leaves the connection to the other session
			// on it (ExchangeManager.ts:742-754).
			m := bindingManager(t)
			ch := newFakeChannel(5540)
			s1, _ := sessionOn(t, m, 1, ch), sessionOn(t, m, 2, ch)
			s1.Close()
			if ch.isClosed() {
				t.Error("the connection closed with one of its sessions")
			}
		})
		t.Run("multiple sessions can share the same TCP connection", func(t *testing.T) {
			m := bindingManager(t)
			ch := newFakeChannel(5540)
			s1, s2 := sessionOn(t, m, 1, ch), sessionOn(t, m, 2, ch)
			if s1.channel != ch || s2.channel != ch {
				t.Error("not shared")
			}
		})
		t.Run("closing one session does not affect sessions on other connections", func(t *testing.T) {
			m := bindingManager(t)
			a, b := newFakeChannel(5540), newFakeChannel(5541)
			sa, sb := sessionOn(t, m, 1, a), sessionOn(t, m, 2, b)
			sa.Close()
			if sb.IsClosed() || b.isClosed() {
				t.Error("affected")
			}
		})
		t.Run("closes the connection with its last session", func(t *testing.T) {
			m := bindingManager(t)
			ch := newFakeChannel(5540)
			s1, s2 := sessionOn(t, m, 1, ch), sessionOn(t, m, 2, ch)
			s1.Close()
			s2.Close()
			if !ch.isClosed() {
				t.Error("the connection outlived its last session")
			}
		})
	})
	t.Run("Channel type detection", func(t *testing.T) {
		t.Parallel()
		t.Run("TCP channels have type TCP", func(t *testing.T) {
			m := bindingManager(t)
			ch := newFakeChannel(5540)
			if s := sessionOn(t, m, 1, ch); s.Transport() != route.TransportTCP || s.UsesMRP() || s.Channel() != ch {
				t.Errorf("transport %v, MRP %v, channel %v", s.Transport(), s.UsesMRP(), s.Channel())
			}
		})
		t.Run("UDP channels have type UDP", func(t *testing.T) {
			m := bindingManager(t)
			s, _ := newSecurePair(t, m, 1, false)
			if s.Transport() != route.TransportUDP || !s.UsesMRP() || s.Channel() != nil {
				t.Errorf("transport %v, MRP %v, channel %v", s.Transport(), s.UsesMRP(), s.Channel())
			}
		})
	})
	t.Run("sends on the connection, not the socket", func(t *testing.T) {
		t.Parallel()
		m := bindingManager(t)
		ch := newFakeChannel(5540)
		s := sessionOn(t, m, 1, ch)
		x, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := x.Send(context.Background(), 0, nil, SendOptions{SuppressAck: true}); err != nil {
			t.Fatal(err)
		}
		ch.mu.Lock()
		n := len(ch.sent)
		ch.mu.Unlock()
		if n != 1 {
			t.Errorf("%d messages on the connection, want 1", n)
		}
	})
}

// TestRouteBindsTheCarrier: the route names the carrier, not a pointer's
// identity. A UDP route to the very address of an attached TCP channel
// is another route and never selects the channel — on an unsecured
// session, a secure one, or the session a datagram from the socket
// opens; the session's transport is read off its route; a TCP route of
// no attached channel, the zero route and a channel that is not TCP are
// refused; two connections to one address are two routes.
func TestRouteBindsTheCarrier(t *testing.T) {
	t.Parallel()
	t.Run("a UDP route equal in address to a channel's never selects it", func(t *testing.T) {
		t.Parallel()
		m := bindingManager(t)
		ch := newFakeChannel(5540)
		tcp := attach(t, m, ch)
		udp := route.UDP(tcp.AddrPort())
		if udp == tcp || udp.AddrPort() != tcp.AddrPort() {
			t.Fatalf("routes %v and %v", udp, tcp)
		}
		u, err := m.NewUnsecuredSession(udp, nil)
		if err != nil {
			t.Fatal(err)
		}
		if u.Channel() != nil || u.Transport() != route.TransportUDP || !u.UsesMRP() {
			t.Fatalf("unsecured session on %v: channel %v, transport %s", udp, u.Channel(), u.Transport())
		}
		s, err := m.NewSecureSession(SecureSessionConfig{
			ID: 9, Route: udp, FabricIndex: 1,
			Channel:        channel.Config{EncryptKey: keyI2R, DecryptKey: keyR2I, LocalNodeID: 0x1111, PeerNodeID: 0x2222, PeerSessionID: 0x7009},
			PeerParameters: PeerParameters(nil),
		})
		if err != nil {
			t.Fatal(err)
		}
		if s.Channel() != nil || s.Transport() != route.TransportUDP {
			t.Fatalf("secure session on %v: channel %v, transport %s", udp, s.Channel(), s.Transport())
		}
		if got := tcpSession(t, m, tcp); got.Channel() != ch || got.Transport() != route.TransportTCP || got.UsesMRP() {
			t.Fatalf("session on %v: channel %v, transport %s", tcp, got.Channel(), got.Transport())
		}
	})
	t.Run("a datagram from the socket at a channel's address opens a UDP session", func(t *testing.T) {
		t.Parallel()
		m := bindingManager(t)
		h, calls := recordingHandler(nil)
		m.SetProtocolHandler(mrp.SecureChannelProtocolID, h)
		tcp := attach(t, m, newFakeChannel(5540))
		m.HandleMessage(sigma1Datagram(), route.UDP(tcp.AddrPort()))
		got := waitHandled(t, calls)
		if s := got.x.Session(); s.Channel() != nil || s.Route() != route.UDP(tcp.AddrPort()) {
			t.Fatalf("opened on %v, channel %v", s.Route(), s.Channel())
		}
		got.x.Close()
	})
	t.Run("two connections to one address are two routes", func(t *testing.T) {
		t.Parallel()
		m := bindingManager(t)
		a, b := attach(t, m, newFakeChannel(5540)), attach(t, m, newFakeChannel(5540))
		if a == b || a.AddrPort() != b.AddrPort() {
			t.Fatalf("routes %v and %v", a, b)
		}
		ch := newFakeChannel(5541)
		if again := attach(t, m, ch); again != attach(t, m, ch) {
			t.Fatal("attaching a channel again changed its route")
		}
	})
	t.Run("a route that names no carrier is refused", func(t *testing.T) {
		t.Parallel()
		m := bindingManager(t)
		other := bindingManager(t)
		foreign := attach(t, other, newFakeChannel(5540))
		for _, r := range []route.Route{{}, foreign} {
			if _, err := m.NewUnsecuredSession(r, nil); !errors.Is(err, ErrUnboundRoute) {
				t.Errorf("NewUnsecuredSession(%v) = %v", r, err)
			}
		}
		if _, err := m.AttachChannel(udpChannel{newFakeChannel(5540)}); !errors.Is(err, ErrUnboundRoute) {
			t.Errorf("a UDP channel attached: %v", err)
		}
	})
	t.Run("a dropped connection's route is refused afterwards", func(t *testing.T) {
		t.Parallel()
		m := bindingManager(t)
		ch := newFakeChannel(5540)
		r := attach(t, m, ch)
		s := tcpSession(t, m, r)
		_ = ch.Close(context.Background())
		eventuallyClosed(t, s)
		for {
			_, err := m.NewUnsecuredSession(r, nil)
			if errors.Is(err, ErrUnboundRoute) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	})
}

// udpChannel is a channel that names UDP as its transport.
type udpChannel struct{ *fakeChannel }

func (udpChannel) Transport() route.Transport { return route.TransportUDP }

// tcpSession registers a secure session on the route r.
func tcpSession(t *testing.T, m *Manager, r route.Route) *Session {
	t.Helper()
	s, err := m.NewSecureSession(SecureSessionConfig{
		ID: 10, Route: r, FabricIndex: 1,
		Channel:        channel.Config{EncryptKey: keyI2R, DecryptKey: keyR2I, LocalNodeID: 0x1111, PeerNodeID: 0x2222, PeerSessionID: 0x7010},
		PeerParameters: PeerParameters(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// sigma1Datagram is a Sigma1 a peer opens an unsecured session with.
func sigma1Datagram() []byte {
	hdr := message.Header{MessageCounter: 1, HasSourceNodeID: true, SourceNodeID: 0xAAAA}
	proto := message.ProtocolHeader{Initiator: true, NeedsAck: true, Opcode: uint8(mrp.SCOpcodeSigma1), ExchangeID: 0x1234, ProtocolID: mrp.SecureChannelProtocolID}
	return append(append(headerBytes(hdr), headerBytes(proto)...), 0x15, 0x18)
}

// TestCloseWithAnExpiredContextReleases (#739, ADR 0026 principle 5): a Close
// whose ctx is already done still closes every session and attached
// channel and starts no goroutine afterwards; it returns at once — nil
// when no goroutine of the manager is left, else an error wrapping
// ctx's. synctest.Test fails on a goroutine left in the bubble, so the
// channel's watcher ends too.
func TestCloseWithAnExpiredContextReleases(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		idle, err := NewManager(&mxConn{sent: make(chan struct{}, 64)}, Config{Version: versiontest.Profile(), Clock: newFakeClock()})
		if err != nil {
			t.Fatal(err)
		}
		if err := idle.Close(ctx); err != nil {
			t.Fatalf("Close of an idle manager with an expired ctx = %v, want nil", err)
		}

		m, err := NewManager(&mxConn{sent: make(chan struct{}, 64)}, Config{Version: versiontest.Profile(), Clock: newFakeClock()})
		if err != nil {
			t.Fatal(err)
		}
		ch := newFakeChannel(5540)
		s := sessionOn(t, m, 1, ch)
		if err := m.Close(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Close with an expired ctx = %v, want nil or context.Canceled", err)
		}
		if !s.IsClosed() || !ch.isClosed() {
			t.Fatalf("session closed %v, channel closed %v: want both released", s.IsClosed(), ch.isClosed())
		}
		synctest.Wait()
		if err := m.Close(ctx); err != nil {
			t.Fatalf("a second Close once the watcher ended = %v, want nil", err)
		}
	})
}
