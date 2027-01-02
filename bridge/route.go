// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/logattrs"
	"thingfabric.dev/go-fabric/transport"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/udp"
)

// peerRoute is where a message came from and where its answers go. There are
// three: a UDP peer address ([udpRoute]), a connection ([connRoute]) and a
// session another stack of the node keeps ([foreignRoute]). What differs
// between them is a method; nil is no route, and no route is a nil of one of
// the three.
//
// As a [net.Addr] it names its transport and the peer for a log line.
type peerRoute interface {
	net.Addr
	// send writes one encoded message; a UDP route writes through listener.
	send(listener *udp.Listener, datagram []byte) error
	// needsListener reports whether send cannot do without a listener.
	needsListener() bool
	// usesMRP reports whether MRP runs for the messages of the route: not
	// over a reliable connection (transport/mrp UsesMRP; matter.js
	// packages/protocol/src/session/Session.ts:368-370 at 2fc8945be).
	usesMRP() bool
	// largeMessages reports whether a session on the route carries Large
	// Messages: exactly over a reliable TCP connection.
	largeMessages() bool
	// messageLimit is the largest message one send may carry; ok is false
	// where the UDP limits hold. peerMax, asked over TCP only, is the largest
	// one the peer takes.
	messageLimit(peerMax func() int) (limit int, ok bool)
	// bearer is the pairing report's name of the transport, "ble" or "ip".
	bearer() string
	// kept is the route a subscription keeps for its reports: the one its
	// request came by, without the request's exchange.
	kept() peerRoute
}

// connectionOf is dst as a connection, nil for any other route. What asks is
// the connections' own bookkeeping: the sessions and handshakes that hold one
// open, and its loss.
func connectionOf(dst peerRoute) *connRoute {
	r, _ := dst.(*connRoute)
	return r
}

// foreignOf is dst as the session of another stack, nil for any other route.
// That stack sends, acknowledges and retransmits, so what the bridge does for
// its own sessions branches off there.
func foreignOf(dst peerRoute) *foreignRoute {
	r, _ := dst.(*foreignRoute)
	return r
}

// udpRoute is a UDP peer address, sent to through the bridge's listener.
type udpRoute struct{ *net.UDPAddr }

// routeOf is addr as a route: addr itself if it is one, that of a UDP peer address, nil for none and for
// an address of another network, which only its connection reaches.
func routeOf(addr net.Addr) peerRoute {
	switch a := addr.(type) {
	case peerRoute:
		return a
	case *net.UDPAddr:
		if a != nil {
			return udpRoute{a}
		}
	}
	return nil
}

func (r udpRoute) send(listener *udp.Listener, datagram []byte) error {
	if listener == nil {
		return fmt.Errorf("%w: listener nil", errNoRoute)
	}
	return listener.Send(r.UDPAddr, datagram)
}

func (udpRoute) needsListener() bool                      { return true }
func (udpRoute) usesMRP() bool                            { return true }
func (udpRoute) largeMessages() bool                      { return false }
func (udpRoute) messageLimit(func() int) (int, bool)      { return 0, false }
func (udpRoute) bearer() string                           { return bearerIP }
func (r udpRoute) kept() peerRoute                        { return r }
func (r *connRoute) send(_ *udp.Listener, d []byte) error { return r.conn.Send(d) }
func (*connRoute) needsListener() bool                    { return false }
func (r *connRoute) usesMRP() bool                        { return mrp.UsesMRP(true, r.conn.Reliable()) }

func (r *connRoute) largeMessages() bool { return r.conn.Reliable() && r.overTCP() }
func (r *connRoute) kept() peerRoute     { return r }

// overTCP reports whether the connection is a TCP one, which its peer address
// says.
func (r *connRoute) overTCP() bool { return connNetwork(r.conn) == "tcp" }

func (r *connRoute) bearer() string {
	if connNetwork(r.conn) == "ble" { // transport/btp Addr
		return bearerBLE
	}
	return bearerIP
}

// messageLimit is the connection's maximum, over TCP bounded by the peer's:
// matter.js MessageChannel.maxPayloadSize takes
// Math.min(channelMax, session.peerMaxTcpMessageSize) on TCP and the channel's
// maximum otherwise
// (packages/protocol/src/protocol/MessageChannel.ts:86-92 at 2fc8945be). A
// connection that names no maximum of its own keeps the UDP limits.
func (r *connRoute) messageLimit(peerMax func() int) (int, bool) {
	limit := r.conn.MaxMessageSize()
	switch {
	case !r.conn.Reliable() || limit <= 0:
		return 0, false
	case r.overTCP():
		return min(limit, peerMax()), true
	}
	return limit, true
}

// The transports a pairing report names.
const (
	bearerIP  = "ip"
	bearerBLE = "ble"
)

// connNetwork names the transport of c's peer address as
// [net.Addr.Network] does — "tcp" for a TCP connection — and "" for one
// without a peer address, which is no transport the callers single out.
func connNetwork(c transport.Conn) string {
	remote := c.Remote()
	if remote == nil {
		return ""
	}
	return remote.Network()
}

// send refuses: a message on a session of another stack goes out on one of its
// exchanges ([foreignRoute.reply], [Bridge.sendForeignChunk]).
func (r *foreignRoute) send(*udp.Listener, []byte) error {
	return fmt.Errorf("%w: a session of another stack", errNoRoute)
}

func (*foreignRoute) needsListener() bool { return false }
func (r *foreignRoute) usesMRP() bool     { return !r.session.LargeMessages() }
func (r *foreignRoute) largeMessages() bool {
	return r.session.LargeMessages()
}

// messageLimit: the session says what payload it carries, not what message
// ([foreignRoute.limits]).
func (*foreignRoute) messageLimit(func() int) (int, bool) { return 0, false }
func (*foreignRoute) bearer() string                      { return bearerIP }
func (r *foreignRoute) kept() peerRoute {
	return &foreignRoute{session: r.session, added: r.added}
}

// kept is the route a subscription made over src keeps ([peerRoute.kept]).
func kept(src peerRoute) peerRoute {
	if src == nil {
		return nil
	}
	return src.kept()
}

// usesMRP reports whether MRP runs for what arrives over src; without a route
// it does, as over UDP.
func usesMRP(src peerRoute) bool { return src == nil || src.usesMRP() }

// carriesLargeMessages reports whether a session on src carries Large
// Messages; without a route it does not.
func carriesLargeMessages(src peerRoute) bool { return src != nil && src.largeMessages() }

// sendVia ships datagram to dst. The listener is the caller's snapshot of
// b.listener, taken under b.mu.
func sendVia(listener *udp.Listener, dst peerRoute, datagram []byte) error {
	if dst == nil {
		return errNoRoute
	}
	return dst.send(listener, datagram)
}

// inbound is one message of a peer as its handler has it: the route it came by,
// which its answers take, and its two headers.
type inbound struct {
	src   peerRoute
	hdr   *message.Header
	proto message.ProtocolHeader
	// replied, set for an IM request ([Bridge.serveIMContained]), is true once a message
	// of its answer went out; the copies of rx share it.
	replied *atomic.Bool
}

// withHeader is rx with the message header hdr.
func (rx inbound) withHeader(hdr *message.Header) inbound {
	rx.hdr = hdr
	return rx
}

// noteReplied notes that a message of rx's answer went out.
func (rx inbound) noteReplied() {
	if rx.replied != nil {
		rx.replied.Store(true)
	}
}

// withLogged is ctx with the message as a served cluster's log line names it.
func (rx inbound) withLogged(ctx context.Context, subject contract.Subject) context.Context {
	return logattrs.WithRequest(ctx, rx.logged(subject))
}

// logged is the message as a log line names it, from the peer subject stands
// for. Another stack's session hands on no message counter ([ForeignExchange]).
func (rx inbound) logged(subject contract.Subject) logattrs.Request {
	fabric, _ := subject.AccessingFabric()
	r := logattrs.Request{Exchange: logattrs.Exchange{FabricIndex: fabric, NodeID: subject.NodeID, SessionID: rx.hdr.SessionID, ExchangeID: rx.proto.ExchangeID}}
	if foreignOf(rx.src) == nil {
		counter := rx.hdr.MessageCounter
		r.MessageID = &counter
	}
	return r
}

// exchange is the message's exchange as this node keys it.
func (rx inbound) exchange() mrp.ExchangeKey { return exchangeOf(rx.hdr, rx.proto) }
