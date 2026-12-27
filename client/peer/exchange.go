// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/peer/PeerExchangeProvider.ts (matter.js) — the order of its steps is the behaviour, held by TestPeerExchangeAfterTheSlot.

package peer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/transport/route"
)

// ErrNotDialable is an exchange that was to run to a link-local address of an
// interface the peer's set is not held to ([Context].Interfaces).
var ErrNotDialable = errors.New("peer: the address is on another interface")

// ErrNoSession is an exchange that was to run on an existing session of a
// peer without one ([ExchangeOptions].RequireExistingSession).
var ErrNoSession = errors.New("peer: no session")

// ExchangeOptions configures [Peer.OpenExchange].
type ExchangeOptions struct {
	// RequireExistingSession never connects: a peer without a session fails
	// the call with [ErrNoSession].
	RequireExistingSession bool
	// AddressOverride sends the exchange to this route instead of the
	// session's; the zero route is the session's. A route the peer's set does
	// not dial ([Set.Dialable]) fails the call with [ErrNotDialable].
	AddressOverride route.Route
	// ConnectionTimeout bounds the wait for a session, as
	// [ConnectOptions].ConnectionTimeout.
	ConnectionTimeout time.Duration
	// Network names the profile whose throttle the exchange, and a connection
	// it needs, take a slot of; "" is the profile of the peer's medium. A name
	// no profile has fails the call with [ErrUnknownNetworkProfile].
	Network string
	// AdditionalMrpDelay, when set, pads the exchange's retransmissions, and
	// those of a connection it needs, in place of the margin of the peer's
	// medium.
	AdditionalMrpDelay *time.Duration
	// RequiredTransport is a hard constraint on the session's transport; nil
	// is none.
	RequiredTransport *route.Transport
	// PreferredTransport overrides the peer's transport preference; nil keeps
	// it.
	PreferredTransport *route.Transport
}

// ConnectOptions are the options of the connection an exchange with o needs.
func (o ExchangeOptions) ConnectOptions() ConnectOptions {
	return ConnectOptions{
		ConnectionTimeout: o.ConnectionTimeout, Network: o.Network, AdditionalMrpDelay: o.AdditionalMrpDelay,
		RequiredTransport: o.RequiredTransport, PreferredTransport: o.PreferredTransport,
	}
}

// OpenExchange opens an exchange of protocol with the peer, on its newest
// session, and connects first when there is none. The exchange holds a slot
// of its network profile until it closes.
func (p *Peer) OpenExchange(ctx context.Context, protocol uint16, opts ExchangeOptions) (*exchange.Exchange, error) {
	if opts.RequireExistingSession {
		return p.openOnSession(ctx, protocol, opts)
	}
	for {
		// A connection takes a slot of its own: it comes before the exchange's
		// slot, or an exchange could hold the last one that it waits for.
		if _, err := p.Connect(ctx, opts.ConnectOptions()); err != nil {
			return nil, err
		}
		x, err := p.openOnSession(ctx, protocol, opts)
		if !errors.Is(err, ErrNoSession) && !errors.Is(err, exchange.ErrSessionClosed) {
			return x, err
		}
		// The session ended after Connect returned, most likely while the
		// exchange waited for its slot: connect again, as matter.js does
		// (packages/protocol/src/peer/PeerExchangeProvider.ts:115-123 at
		// 2fc8945be).
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// openOnSession opens the exchange on the session the peer has once a slot
// is free. The throttle is the named profile's, the margin always the one of
// the peer's medium (PeerExchangeProvider.ts:85-138 at 2fc8945be).
func (p *Peer) openOnSession(ctx context.Context, protocol uint16, opts ExchangeOptions) (*exchange.Exchange, error) {
	if to := opts.AddressOverride.AddrPort().Addr(); !p.Dialable(to) {
		return nil, fmt.Errorf("%w: %s", ErrNotDialable, to)
	}
	networks := p.Networks()
	network, err := networks.Select(p, opts.Network)
	if err != nil {
		return nil, err
	}
	margin, _ := exchange.MarginFor(&networks.ForPeer(p).Margins, protocol)
	if opts.AdditionalMrpDelay != nil {
		margin = *opts.AdditionalMrpDelay
	}
	slot, err := network.Semaphore.Obtain(ctx)
	if err != nil {
		return nil, err
	}
	// The slot is the exchange's from the moment it is open; until then every
	// way out of here gives it back.
	opened := false
	defer func() {
		if !opened {
			slot.Close()
		}
	}()
	s := p.SessionFor(opts.RequiredTransport, opts.PreferredTransport)
	if s == nil {
		return nil, ErrNoSession
	}
	x, err := p.Exchanges().Initiate(s, protocol, exchange.Options{
		AddressOverride: opts.AddressOverride, PeerAdditionalMrpDelay: &margin, OnClosing: slot.Close,
	})
	opened = err == nil
	return x, err
}
