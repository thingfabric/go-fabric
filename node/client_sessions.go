// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/route"
)

// clientSessions joins a client stack's sessions to the node's session
// table and to the bridge's subscription server: the
// [exchange.SessionTable] of the stack's exchange manager.
//
//   - A session id comes from the node's one id space
//     (operational.Manager.AllocateStake) and stays taken while the stack
//     keeps the session (operational.Manager.HoldStake), so an id names one
//     session of the node.
//   - An established CASE session is one the peer can subscribe on
//     (bridge.Bridge.AddForeignSession), and supersedes and is superseded
//     as a session of the bridge is (operational.Manager.EstablishHeld).
//   - A session that begins to close takes its subscriptions with it.
//
// matter.js needs none of it: one SessionManager keeps the sessions of both
// roles (packages/protocol/src/session/SessionManager.ts:750-769 at
// effbe2151).
type clientSessions struct {
	sessions *operational.Manager
	subs     *subscription.Manager
	br       *bridge.Bridge
	clk      clock.Clock
	log      *slog.Logger
	// exchanges is the stack's manager; set by [Node.newClientStack] before
	// the stack serves its socket.
	exchanges *exchange.Manager

	// mu guards held. Nothing is called under it.
	mu   sync.Mutex
	held map[datatype.SessionID]*clientSession
}

// clientSession is one id the stack reserved or holds.
type clientSession struct {
	stake operational.Stake
	// closing is set once the session began to close, or its handshake
	// gave the id back; remove ends its subscriptions, nil until the bridge
	// knows it.
	closing bool
	remove  func()
}

var _ exchange.SessionTable = (*clientSessions)(nil)

func newClientSessions(sec *security, br *bridge.Bridge, clk clock.Clock, log *slog.Logger) *clientSessions {
	return &clientSessions{sessions: sec.sessions, subs: sec.subs, br: br, clk: clk, log: log, held: map[datatype.SessionID]*clientSession{}}
}

// Allocate implements [exchange.SessionTable].
func (c *clientSessions) Allocate(context.Context) (datatype.SessionID, error) {
	stake, err := c.sessions.AllocateStake()
	if err != nil {
		return 0, fmt.Errorf("node: client session id: %w", err)
	}
	c.mu.Lock()
	c.held[stake.ID] = &clientSession{stake: stake}
	c.mu.Unlock()
	return stake.ID, nil
}

// lookup returns what the stack holds under id, nil for nothing.
func (c *clientSessions) lookup(id datatype.SessionID) *clientSession {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held[id]
}

// Hold implements [exchange.SessionTable].
func (c *clientSessions) Hold(id datatype.SessionID) error {
	h := c.lookup(id)
	if h == nil {
		return operational.ErrStakeLost
	}
	return c.sessions.HoldStake(h.stake)
}

// Established implements [exchange.SessionTable]. The bridge knows the
// session before the supersession names it.
func (c *clientSessions) Established(s *exchange.Session) {
	h := c.lookup(s.ID())
	if h == nil {
		return
	}
	d := descriptorOf(s)
	if d.AuthMode != datatype.AuthModeCASE {
		return
	}
	remove, err := c.br.AddForeignSession(foreignSession{s: s, mgr: c.exchanges})
	if err != nil {
		c.log.Warn("node.client_session.not_served", slog.Int("session_id", int(s.ID())), slog.Any("err", err))
		return
	}
	c.mu.Lock()
	closing := h.closing
	h.remove = remove
	c.mu.Unlock()
	if closing {
		// It began to close since: Closing found nothing to remove.
		remove()
		return
	}
	c.sessions.EstablishHeld(h.stake, operational.HeldSession{FabricIndex: d.Fabric, PeerNodeID: d.PeerNodeID, PeerCATs: d.PeerCATs})
}

// Closing implements [exchange.SessionTable].
func (c *clientSessions) Closing(ctx context.Context, s *exchange.Session, flush bool) {
	if flush {
		c.flush(ctx, s.ID())
	}
	c.mu.Lock()
	h := c.held[s.ID()]
	var remove func()
	if h != nil {
		h.closing = true
		remove, h.remove = h.remove, nil
	}
	c.mu.Unlock()
	if remove != nil {
		remove()
	}
}

// Release implements [exchange.SessionTable].
func (c *clientSessions) Release(id datatype.SessionID) {
	c.mu.Lock()
	h := c.held[id]
	delete(c.held, id)
	c.mu.Unlock()
	if h != nil {
		c.sessions.ReleaseStake(h.stake)
	}
}

// clientFlushBudget bounds the flush of the subscriptions on a client
// stack's sessions before the sessions close: several times the wait for one
// report's answer, as the bridge bounds its own at Stop.
const clientFlushBudget = 2 * time.Second

// flush reports what the subscriptions of the sessions ids owe — the
// ShutDown event of a stopping node among it — before those close.
func (c *clientSessions) flush(ctx context.Context, ids ...datatype.SessionID) {
	ctx, cancel := clock.WithTimeout(ctx, c.clk, clientFlushBudget)
	defer cancel()
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() { c.subs.FlushSession(ctx, id) })
	}
	wg.Wait()
}

// flushAll is [clientSessions.flush] for every session of the stack: the
// stack closes before the bridge does, whose own flush would find its
// subscriptions gone. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:1189-1205 at effbe2151
// (closeAllSessions: closeSubscriptionsForShutdown on every session).
func (c *clientSessions) flushAll(ctx context.Context) {
	c.mu.Lock()
	ids := make([]datatype.SessionID, 0, len(c.held))
	for id, h := range c.held {
		if h.remove != nil {
			ids = append(ids, id)
		}
	}
	c.mu.Unlock()
	if len(ids) > 0 {
		c.flush(ctx, ids...)
	}
}

// serveClientSession hands a request that arrived on a session of a client
// stack to the bridge's server ([interaction.ServerConfig].Serve): every
// request, with the messages that follow in its interaction, so it is served
// as on a session of the bridge — by the endpoint tree of the moment, under
// the same gates and bounds.
//
// A command finds the session itself by its identity (core.WithInvokeSession,
// the *exchange.Session): the bridge's registry holds none under its id.
func (n *Node) serveClientSession(ctx context.Context, x *exchange.Exchange, opcode uint8, payload []byte) error {
	return n.br.ServeRequest(ctx, x.Session().ID(), foreignExchange{x}, opcode, payload)
}

// descriptorOf is what s says about its peer, the identity its CASE
// handshake authenticated (client/handshake sets it from the peer's NOC),
// as [bridge.OperationalSessionLookup] reads it of a session of the bridge.
func descriptorOf(s *exchange.Session) bridge.SessionDescriptor {
	return bridge.SessionDescriptor{
		AuthMode:    s.AuthMode(),
		Fabric:      s.FabricIndex(),
		PeerNodeID:  s.PeerNodeID(),
		PeerCATs:    s.CaseAuthenticatedTags(),
		LocalNodeID: s.NodeID(),
	}
}

// foreignSession is a client-stack session as the bridge's subscription
// server uses it.
type foreignSession struct {
	s   *exchange.Session
	mgr *exchange.Manager
}

var _ bridge.ForeignSession = foreignSession{}

// ID implements [bridge.ForeignSession].
func (s foreignSession) ID() datatype.SessionID { return s.s.ID() }

// Descriptor implements [bridge.ForeignSession].
func (s foreignSession) Descriptor() bridge.SessionDescriptor { return descriptorOf(s.s) }

// Identity implements [bridge.ForeignSession]: the *exchange.Session, by
// which the node finds the session a command came on
// ([invokingClientSession]).
func (s foreignSession) Identity() any { return s.s }

// AttestationChallenge implements [bridge.ForeignSession].
func (s foreignSession) AttestationChallenge() []byte { return s.s.AttestationChallenge() }

// PeerAddr implements [bridge.ForeignSession].
func (s foreignSession) PeerAddr() net.Addr {
	if a := s.s.Route().AddrPort(); a.IsValid() {
		return net.UDPAddrFromAddrPort(a)
	}
	return nil
}

// LargeMessages implements [bridge.ForeignSession].
func (s foreignSession) LargeMessages() bool { return s.s.Transport() == route.TransportTCP }

// MaxPayload implements [bridge.ForeignSession].
func (s foreignSession) MaxPayload() int { return s.s.MaxPayloadSize() }

// Initiate implements [bridge.ForeignSession]. A report the peer leaves
// unanswered does not lose the peer: matter.js
// packages/node/src/node/server/InteractionServer.ts:96-97, :799-804 at
// effbe2151 (SUBSCRIPTION_EXCHANGE_OPTIONS, suppressPeerLoss).
func (s foreignSession) Initiate() (bridge.ForeignExchange, error) {
	x, err := s.mgr.Initiate(s.s, im.InteractionModelProtocolID, exchange.Options{SuppressPeerLoss: true})
	if err != nil {
		return nil, err
	}
	return foreignExchange{x}, nil
}

// InitiateBDX implements [bridge.ForeignSession].
func (s foreignSession) InitiateBDX() (bdx.Exchange, error) {
	x, err := s.mgr.Initiate(s.s, bdx.ProtocolID, exchange.Options{})
	if err != nil {
		return nil, err
	}
	return exchange.NewBDXExchange(x), nil
}

// foreignExchange is an exchange of a client stack as the bridge's
// subscription server uses it.
type foreignExchange struct{ x *exchange.Exchange }

var _ bridge.ForeignExchange = foreignExchange{}

// ID implements [bridge.ForeignExchange].
func (x foreignExchange) ID() datatype.ExchangeID { return x.x.ID() }

// Send implements [bridge.ForeignExchange].
func (x foreignExchange) Send(ctx context.Context, opcode uint8, payload []byte, opts bridge.ForeignSendOptions) error {
	return x.x.Send(ctx, opcode, payload, exchange.SendOptions{ExpectAckOnly: opts.Last, DisableMRP: opts.Once, AckWaitAbort: opts.Abort})
}

// Receive implements [bridge.ForeignExchange]. Without a timeout the wait
// is the exchange's own, matter.js's for a message the peer owes
// (packages/protocol/src/protocol/MessageExchange.ts:894-920 at effbe2151).
func (x foreignExchange) Receive(ctx context.Context, timeout time.Duration, abort <-chan struct{}) (opcode uint8, payload []byte, err error) {
	msg, err := x.x.Next(ctx, exchange.ReceiveOptions{Timeout: timeout, Abort: abort})
	if err != nil {
		return 0, nil, err
	}
	return msg.Opcode, msg.Payload, nil
}

// Close implements [bridge.ForeignExchange].
func (x foreignExchange) Close() { x.x.Close() }
