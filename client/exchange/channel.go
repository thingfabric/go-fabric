// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"

	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/route"
)

// Channel is a connected carrier a session sends on in place of the
// manager's socket: a TCP connection (a *transport/tcp.Conn satisfies it).
// matter.js binds every session to a channel — the UDP socket's address or
// a TcpChannel (packages/protocol/src/transport/tcp/TcpChannel.ts:43 at
// effbe2151); here a session without one sends on the manager's [Conn].
// The channel names its transport itself, as matter.js's MessageChannel
// names its type (packages/protocol/src/protocol/MessageChannel.ts:74).
type Channel interface {
	// Transport is the channel's transport; the manager binds
	// [route.TransportTCP] channels only.
	Transport() route.Transport
	// Send sends one framed message.
	Send(msg []byte) error
	// Reliable reports a carrier the layers above run no MRP over
	// (Session.ts:368-369) — true for TCP.
	Reliable() bool
	// MaxMessageSize is the largest message Send accepts.
	MaxMessageSize() int
	// Remote is the peer's address.
	Remote() net.Addr
	// Close closes the connection and releases what it holds even when
	// ctx is already done; ctx bounds only a wait for the carrier's own
	// goroutines, and an error wrapping ctx's reports one cut short (ADR
	// 0026 principle 5). The manager calls it from a session's close,
	// which may run on the carrier's own receive path, so an
	// implementation does not wait there for the handler that called it.
	Close(ctx context.Context) error
	// Closed is closed once the connection is.
	Closed() <-chan struct{}
}

// ErrTransportClosed is the cause an exchange or session of a TCP
// connection is closed with when the connection drops — matter.js
// TransportClosedError("TCP connection dropped")
// (packages/protocol/src/protocol/ExchangeManager.ts:724-740 at effbe2151).
var ErrTransportClosed = errors.New("exchange: TCP connection dropped")

// ErrUnboundRoute is the error a session is refused with when its route
// names no carrier of the manager: the zero route, a TCP route whose
// connection is not (or no longer) attached, a channel of a transport the
// manager does not bind.
var ErrUnboundRoute = errors.New("exchange: route names no carrier of the manager")

// AttachChannel registers ch with the manager and returns the route that
// names it: a TCP route to ch's remote address with a connection id of its
// own. A session the manager opens on this route —
// [Manager.NewUnsecuredSession], [Manager.NewSecureSession], one a
// message received on ch creates — is bound to ch, sends on it, runs no
// MRP when it is reliable and never moves to another address. A UDP
// route to the same address is another route and never selects ch. When
// ch closes, every session bound to it is closed with
// [ErrTransportClosed] (ExchangeManager.ts:724-740 at effbe2151); when the
// last of them closes, so does ch (:748-755, :779-784). It is matter.js's
// ServerAddress with type "tcp" a session's channel is opened for
// (packages/protocol/src/peer/PeerSet.ts:274-304). Attaching ch again
// returns its route. A channel whose transport is not TCP, or whose remote
// address is not an IP address and port, is refused with [ErrUnboundRoute]:
// no route could name it.
func (m *Manager) AttachChannel(ch Channel) (route.Route, error) {
	if t := ch.Transport(); t != route.TransportTCP {
		return route.Route{}, fmt.Errorf("%w: a %s channel", ErrUnboundRoute, t)
	}
	remote := remoteAddrPort(ch.Remote())
	if !remote.IsValid() {
		return route.Route{}, fmt.Errorf("%w: a channel to %v, not an IP address and port", ErrUnboundRoute, ch.Remote())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.channelRoutes[ch]; ok {
		return r, nil
	}
	m.lastChannel++
	r := route.TCP(remote, m.lastChannel)
	m.channels[r] = ch
	m.channelRoutes[ch] = r
	if !m.closed {
		m.startWorkLocked(func() { m.watchChannel(ch) })
	}
	return r, nil
}

// remoteAddrPort is a channel's remote address as an address and port,
// the zero value for an address of no IP network.
func remoteAddrPort(a net.Addr) netip.AddrPort {
	switch r := a.(type) {
	case *net.TCPAddr:
		return r.AddrPort()
	case *net.UDPAddr:
		return r.AddrPort()
	}
	return netip.AddrPort{}
}

// bind is the channel a session on r sends on: none for a UDP or BLE
// route (the manager's [Conn]), the attached channel for a TCP route. A
// UDP route never selects a channel, whatever its address. A route that
// names no carrier — the zero route, a TCP route of no attached channel, a
// UDP or BLE route of another transport than a [TransportNamer] Conn
// names — is [ErrUnboundRoute]. The caller registers the session with
// [Manager.stillBound] under the same hold of m.mu that enters it.
func (m *Manager) bind(r route.Route) (Channel, error) {
	if !r.IsValid() {
		return nil, fmt.Errorf("%w: %s", ErrUnboundRoute, r)
	}
	if r.Transport() != route.TransportTCP {
		if n, ok := m.conn.(TransportNamer); ok && n.Transport() != r.Transport() {
			return nil, fmt.Errorf("%w: %s on a %s connection", ErrUnboundRoute, r, n.Transport())
		}
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if ch := m.channels[r]; ch != nil {
		return ch, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrUnboundRoute, r)
}

// stillBound reports, with m.mu held, whether ch — the channel [Manager.bind]
// returned for r — is still attached: a channel that closed between the
// bind and the registration has had its sessions evicted already, and a
// session registered on it then would never be (review of PR A, F1). A
// session without a channel is always bound.
func (m *Manager) stillBound(r route.Route, ch Channel) error {
	if ch == nil || m.channels[r] == ch {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrTransportClosed, r)
}

// watchChannel evicts ch's sessions once it closes (ExchangeManager.ts:724-740
// at effbe2151).
func (m *Manager) watchChannel(ch Channel) {
	<-ch.Closed()
	m.mu.Lock()
	r := m.channelRoutes[ch]
	delete(m.channelRoutes, ch)
	delete(m.channels, r)
	var bound []*Session
	for _, s := range m.sessions {
		if s.channel == ch {
			bound = append(bound, s)
		}
	}
	for _, s := range m.unsecured {
		if s.channel == ch {
			bound = append(bound, s)
		}
	}
	m.mu.Unlock()
	for _, s := range bound {
		m.log.Debug("matter.controller.tcp_session_evicted", "session_id", int(s.id))
		s.closeWith(ErrTransportClosed)
	}
}

// closeChannelIfLast closes ch when no session is bound to it any more —
// ExchangeManager.ts:742-784 (#closeTcpChannelIfLastSession), CHIP's
// behaviour.
func (m *Manager) closeChannelIfLast(ch Channel) {
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.channel == ch {
			m.mu.Unlock()
			return
		}
	}
	for _, s := range m.unsecured {
		if s.channel == ch {
			m.mu.Unlock()
			return
		}
	}
	m.mu.Unlock()
	m.log.Debug("matter.controller.tcp_last_session_closed")
	_ = ch.Close(m.lifetime)
}

// HandleChannelMessage processes one message received on ch: the
// transport/tcp Handler of a connection the manager's sessions use. A
// channel not yet attached — an inbound connection — is attached first, so
// the session the message opens is bound to it. A message of a channel
// the manager refuses to attach is dropped.
func (m *Manager) HandleChannelMessage(ch Channel, msg []byte) {
	r, err := m.AttachChannel(ch)
	if err != nil {
		m.log.Debug("matter.controller.drop", "reason", "channel", "err", err)
		return
	}
	m.HandleMessage(msg, r)
}

// send transmits datagram on s: on its channel, else on the manager's
// [Conn] to dest (an address override or the session's route).
func (m *Manager) send(s *Session, dest route.Route, datagram []byte) error {
	if s.channel != nil {
		return s.channel.Send(datagram)
	}
	return m.conn.Send(dest.UDPAddr(), datagram)
}

// Transport is the carrier of the session, read off its route — matter.js
// keeps the channel on the session (Session.ts:50, the channel getter
// :361) and the channel names its type (MessageChannel.ts:74).
func (s *Session) Transport() route.Transport { return s.Route().Transport() }

// Channel is the connection a TCP session is bound to, nil for a session
// over UDP or BLE — matter.js Session.channel's transportChannel
// (packages/protocol/src/session/Session.ts:361, MessageChannel.ts:145 at
// effbe2151). Closing it severs the connection under the session without
// telling the peer anything, as matter.js's cert controller does to drop a
// TCP session (support/chip-testing/src/cert/
// InProcessControllerAdapter.ts:1873-1901, severTransportConnection); the
// manager then evicts the sessions bound to it (watchChannel).
func (s *Session) Channel() Channel { return s.channel }

// MaxPayloadSize is the largest message payload an exchange of the
// session sends: [MaxPayloadSize] over UDP, over TCP the largest message
// the session sends ([Session.PeerMaxTCPMessageSize] under the channel's
// own limit) less the Matter message overhead (MessageExchange.ts:478-482,
// :189 at effbe2151).
func (s *Session) MaxPayloadSize() int {
	if s.channel != nil {
		return s.maxTCPMessageSize() - (26 + 12 + 16)
	}
	return MaxPayloadSize
}

// MaxUDPMessageSize is the largest Matter message a UDP datagram carries:
// the IPv6 minimum MTU less the IP and UDP headers. Every node accepts it,
// so a peer's TCP limit is never taken below it. Mirrors matter.js
// packages/general/src/net/udp/UdpSocket.ts:12 at effbe2151
// (MAX_UDP_MESSAGE_SIZE = 1280 - 48).
const MaxUDPMessageSize = 1280 - 48

// PeerMaxTCPMessageSize is the largest message the peer accepts over TCP:
// the MAX_TCP_MESSAGE_SIZE it announced, the spec default of 64000 when it
// announced none or 0, and never below [MaxUDPMessageSize] — "a smaller
// value would leave no room to send anything". Only meaningful for a
// session on a TCP channel. Mirrors matter.js Session.peerMaxTcpMessageSize
// (packages/protocol/src/session/Session.ts:229-239 at effbe2151, matter.js
// #4793; the fallback SessionParameters.ts:66-73, :187).
func (s *Session) PeerMaxTCPMessageSize() int {
	s.mu.Lock()
	announced := s.params.MaxTCPMessageSize
	s.mu.Unlock()
	if announced == 0 {
		announced = sessionparams.DefaultMaxTCPMessageSize
	}
	return max(int(announced), MaxUDPMessageSize)
}

// maxTCPMessageSize is the largest message the session sends on its TCP
// channel: the channel's own limit, capped at what the peer accepts,
// "because the peer closes the connection when it receives a larger
// message" (MessageChannel.ts:77-92 maxPayloadSize at effbe2151).
func (s *Session) maxTCPMessageSize() int {
	return min(s.channel.MaxMessageSize(), s.PeerMaxTCPMessageSize())
}

// checkSize refuses a datagram above the session's TCP limit instead of
// sending it: the peer would close the connection, which ends every
// exchange on it. A session without a channel is not checked here.
// Mirrors matter.js MessageChannel.send (MessageChannel.ts:104-112 at
// effbe2151).
func (s *Session) checkSize(datagram []byte) error {
	if s.channel == nil {
		return nil
	}
	if limit := s.maxTCPMessageSize(); len(datagram) > limit {
		return fmt.Errorf("%w: %d bytes to %s, the TCP limit is %d; split it by MaxPayloadSize", ErrMessageTooLarge, len(datagram), s.channel.Remote(), limit)
	}
	return nil
}
