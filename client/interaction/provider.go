// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"context"
	"errors"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/transport/route"
)

// Path floors of the base exchange provider: the CapabilityMinima
// minimums a peer that reports none is assumed to support. Mirrors
// matter.js packages/protocol/src/protocol/ExchangeProvider.ts:86-91 at
// effbe2151.
const (
	DefaultReadPathsSupported      = 9
	DefaultSubscribePathsSupported = 3
)

// ErrNoSession is a provider without a session to run the exchange on —
// matter.js's SessionClosedError "No existing session to <address>"
// (packages/protocol/src/peer/PeerExchangeProvider.ts:116-118 at
// effbe2151), kept under this name — and a closed dedicated session.
var ErrNoSession = errors.New("interaction: no session")

// ExchangeOptions configures [Provider.InitiateExchange] — the part of
// matter.js NewExchangeOptions (ExchangeProvider.ts:20-63) the controller
// uses.
type ExchangeOptions struct {
	// RequireExistingSession uses the newest session and never connects.
	RequireExistingSession bool
	// AddressOverride sends the exchange to this route instead of the
	// session's; the zero route is the session's.
	AddressOverride route.Route
	// ConnectionTimeout bounds the connection a peer provider waits for:
	// 0 is the peer set's default, negative waits without bound (matter.js
	// Forever, ClientInteraction.ts:1163).
	ConnectionTimeout time.Duration
	// Network names the network profile whose throttle the exchange (and a
	// connection it starts) takes a slot of; "" is the peer's medium
	// profile — matter.js ClientRequest.network
	// (packages/protocol/src/action/client/ClientRequest.ts:14-24 at
	// effbe2151), "unlimited" disabling the throttle, "icdLit" the priority
	// network of an await-mode LIT ICD (SustainedSubscription.ts:133-149).
	Network string
	// AdditionalMrpDelay, when set, overrides the peer-medium MRP margin of
	// the exchange (ClientRequest.ts:26-32).
	AdditionalMrpDelay *time.Duration
	// RequiredTransport is a hard transport constraint: an exchange on a
	// session over it, established over it when none is — TCP for a large
	// message (ClientInteraction.ts:1260). nil for none. A provider bound to
	// one session ignores it (ClientRequest.ts:96-99).
	RequiredTransport *route.Transport
	// PreferredTransport overrides the peer's transport preference.
	PreferredTransport *route.Transport
}

// ClientRequest is what every interaction request carries for its
// exchange — matter.js ClientRequest (action/client/ClientRequest.ts:13-102
// at effbe2151): the network profile, the MRP margin override and the
// address override. It is embedded in [ReadRequest], [SubscribeRequest],
// [WriteOptions] and [InvokeOptions].
type ClientRequest struct {
	// Network is [ExchangeOptions].Network; "" is the interaction's
	// [Config].Network (ClientInteraction.ts:1250, :765).
	Network string
	// AdditionalMrpDelay is [ExchangeOptions].AdditionalMrpDelay.
	AdditionalMrpDelay *time.Duration
	// AddressOverride is where this interaction's messages go in place of
	// the session's address, which stays what it is for every other exchange
	// — matter.js ClientRequest.addressOverride (ClientRequest.ts:34-40 at
	// effbe2151), passed to the exchange at ClientInteraction.ts:1279; it is
	// [ExchangeOptions].AddressOverride. An invoke that carries one goes on
	// its own (ClientInteraction.ts:229).
	// The zero route is the session's.
	AddressOverride route.Route
	// LargeMessage makes the interaction run over TCP, for a request or an
	// answer that a UDP datagram has no room for. Without a TCP session it
	// connects one, and it fails when that fails; it does not fall back to UDP
	// as a mere preference does. peer.ErrTCPUnsupported says that the peer
	// announced TCP and refused it. nil and false are no requirement; an
	// invoke infers one from its commands for nil only
	// (ClientRequest.ts:84-101, ClientInteraction.ts:726-729 at effbe2151).
	LargeMessage *bool
	// RequireExistingSession runs the interaction only on a session that
	// exists when it starts: a peer without an active session fails it with
	// [ErrNoSession] at once, where it would be connected first. A message
	// that nobody misses, such as a hint to a peer that is there, takes it. It
	// is [ExchangeOptions].RequireExistingSession. A provider bound to one
	// session never establishes one, so it changes nothing there; an invoke
	// that carries it goes on its own; [Interaction.Subscribe] refuses it
	// with Sustain ([ErrMalformedRequest]), whose loop connects again after
	// each loss. Mirrors matter.js ClientRequest.requireExistingSession
	// (packages/protocol/src/action/client/ClientRequest.ts:42-55 at
	// effbe2151), passed to the exchange at ClientInteraction.ts:1280.
	RequireExistingSession bool
}

// large reports a large-message request.
func (r ClientRequest) large() bool { return r.LargeMessage != nil && *r.LargeMessage }

// exchangeOptions are the exchange options of the request: a large message
// requires TCP (ClientInteraction.ts:1260).
func (r ClientRequest) exchangeOptions() ExchangeOptions {
	o := ExchangeOptions{
		Network: r.Network, AdditionalMrpDelay: r.AdditionalMrpDelay, AddressOverride: r.AddressOverride,
		RequireExistingSession: r.RequireExistingSession,
	}
	if r.large() {
		tcp := route.TransportTCP
		o.RequiredTransport = &tcp
	}
	return o
}

// Provider gives an interaction its exchanges — matter.js ExchangeProvider
// (ExchangeProvider.ts:72-118).
type Provider interface {
	// InitiateExchange opens an IM exchange with the peer.
	InitiateExchange(ctx context.Context, opts ExchangeOptions) (*exchange.Exchange, error)
	// PeerAddress is the peer's address, false for an uncommissioned peer
	// (a PASE session).
	PeerAddress() (exchange.PeerAddress, bool)
	// MaximumPeerResponseTime is the longest wait for the peer's answer.
	MaximumPeerResponseTime(ept time.Duration, includeSending bool) time.Duration
	// VerifyReachability verifies the peer answers, driving recovery; the
	// base reports reachable (ExchangeProvider.ts:115-117 at effbe2151).
	VerifyReachability(ctx context.Context) bool
	// ReadPathsSupported and SubscribePathsSupported are the peer's path
	// floors (ExchangeProvider.ts:86-91 at effbe2151).
	ReadPathsSupported() int
	SubscribePathsSupported() int
	// MaxPathsPerInvoke is the number of commands the peer takes in one
	// InvokeRequest. A provider that knows no peer answers 0; the
	// interaction reads anything below 1 as 1. Mirrors matter.js
	// ExchangeProvider.maxPathsPerInvoke, an abstract member every
	// provider declares whose value may be undefined
	// (packages/protocol/src/protocol/ExchangeProvider.ts:79-80 at
	// effbe2151), read as `maxPathsPerInvoke ?? 1`
	// (packages/protocol/src/action/client/ClientInteraction.ts:731 at
	// effbe2151).
	MaxPathsPerInvoke() int
	// Connect connects to the peer ahead of an exchange; a provider that is
	// already connected returns nil. The interaction calls it before it
	// queues a command for a batch. Mirrors matter.js
	// ExchangeProvider.connect, whose default is a no-op "(already
	// connected)" (ExchangeProvider.ts:103-108 at effbe2151), awaited by
	// #invokeWithBatching without a probe (ClientInteraction.ts:765-770 at
	// effbe2151).
	Connect(ctx context.Context, opts ExchangeOptions) error
	// Session is the dedicated session, or the newest one; nil for none.
	Session() *exchange.Session
	// Manager is the exchange manager the sessions live on.
	Manager() *exchange.Manager
}

// SessionProvider is the provider bound to session s of mgr — matter.js
// DedicatedChannelExchangeProvider (ExchangeProvider.ts:123-165).
func SessionProvider(mgr *exchange.Manager, s *exchange.Session) Provider {
	return &sessionProvider{mgr: mgr, s: s}
}

type sessionProvider struct {
	mgr *exchange.Manager
	s   *exchange.Session
}

func (p *sessionProvider) InitiateExchange(_ context.Context, opts ExchangeOptions) (*exchange.Exchange, error) {
	return p.mgr.Initiate(p.s, im.InteractionModelProtocolID, exchange.Options{AddressOverride: opts.AddressOverride})
}

// PeerAddress is NodeSession.peerAddress (ExchangeProvider.ts:160-164): a
// CASE session's (fabric index, peer node id).
func (p *sessionProvider) PeerAddress() (exchange.PeerAddress, bool) {
	if p.s.FabricIndex() == 0 || p.s.PeerNodeID() == 0 {
		return exchange.PeerAddress{}, false
	}
	return exchange.PeerAddress{FabricIndex: p.s.FabricIndex(), NodeID: p.s.PeerNodeID()}, true
}

// MaximumPeerResponseTime is ExchangeManager.calculateMaximumPeerResponseTimeMsFor
// on the session (ExchangeProvider.ts:149-158).
func (p *sessionProvider) MaximumPeerResponseTime(ept time.Duration, includeSending bool) time.Duration {
	if ept == 0 {
		ept = exchange.DefaultExpectedProcessingTime
	}
	if !p.s.UsesMRP() {
		// A reliable channel (BTP) waits the channel's time (MRP.ts:111-113).
		return exchange.ReliableMaxPeerResponseTime(ept)
	}
	// Our own retransmissions carry the manager's local pad — matter.js
	// ExchangeManager.ts:607-619 passes localAdditionalMrpDelay and
	// localFixedMrpBackoff (W4-ctlim-07).
	local := exchange.IntervalsOf(p.mgr.LocalParameters())
	pad := p.mgr.LocalPad()
	if !includeSending {
		return exchange.MaxPeerResponseTime(nil, false, local, ept, pad)
	}
	peerIntervals := exchange.IntervalsOf(p.s.Parameters())
	return exchange.MaxPeerResponseTime(&peerIntervals, p.s.IsPeerActive(), local, ept, pad)
}

func (p *sessionProvider) VerifyReachability(context.Context) bool { return true }

// MaxPathsPerInvoke is the dedicated session's (ExchangeProvider.ts:131-133
// at effbe2151).
func (p *sessionProvider) MaxPathsPerInvoke() int { return int(p.s.Parameters().MaxPathsPerInvoke) }

// Connect is the base's no-op: the dedicated session is the connection
// (DedicatedChannelExchangeProvider, ExchangeProvider.ts:123-165, does not
// override the base's connect, :103-108 at effbe2151).
func (p *sessionProvider) Connect(context.Context, ExchangeOptions) error { return nil }

func (p *sessionProvider) ReadPathsSupported() int { return DefaultReadPathsSupported }

func (p *sessionProvider) SubscribePathsSupported() int { return DefaultSubscribePathsSupported }
func (p *sessionProvider) Session() *exchange.Session   { return p.s }
func (p *sessionProvider) Manager() *exchange.Manager   { return p.mgr }

// PeerProvider is the provider over peer p — matter.js
// PeerExchangeProvider (packages/protocol/src/peer/PeerExchangeProvider.ts:20-157):
// each exchange runs on the peer's newest session, connecting first
// unless RequireExistingSession is set (:74-144), reachability is the
// peer's (:70-72).
func PeerProvider(p *peer.Peer) Provider { return &peerProvider{p: p} }

// ForPeer returns the interaction over peer p.
func ForPeer(p *peer.Peer, cfg Config) *Interaction { return Bind(PeerProvider(p), cfg) }

type peerProvider struct {
	p *peer.Peer
}

// The exchange takes a slot of the network profile opts names (the
// peer's medium profile by default), released when it closes, and pads
// its sends with opts.AdditionalMrpDelay, else the medium profile's
// messaging margin (PeerExchangeProvider.ts:85-138 at effbe2151): the throttle follows the named profile, the
// margin always the medium's.
func (p *peerProvider) InitiateExchange(ctx context.Context, opts ExchangeOptions) (*exchange.Exchange, error) {
	for {
		if !opts.RequireExistingSession {
			if _, err := p.p.Connect(ctx, peer.ConnectOptions{
				ConnectionTimeout: opts.ConnectionTimeout, Network: opts.Network, AdditionalMrpDelay: opts.AdditionalMrpDelay,
				RequiredTransport: opts.RequiredTransport, PreferredTransport: opts.PreferredTransport,
			}); err != nil {
				return nil, err
			}
		}
		networks := p.p.Networks()
		network, err := networks.Select(p.p, opts.Network)
		if err != nil {
			return nil, err
		}
		margin, _ := exchange.MarginFor(&networks.ForPeer(p.p).Margins, im.InteractionModelProtocolID)
		if opts.AdditionalMrpDelay != nil {
			margin = *opts.AdditionalMrpDelay
		}
		slot, err := network.Semaphore.Obtain(ctx)
		if err != nil {
			return nil, err
		}
		// The newest session over the first resolved transport that has one
		// (PeerExchangeProvider.ts:104-115).
		s := p.p.SessionFor(opts.RequiredTransport, opts.PreferredTransport)
		if s == nil {
			slot.Close()
			if opts.RequireExistingSession {
				return nil, ErrNoSession
			}
			// The session closed between connect and here: connect again
			// (PeerExchangeProvider.ts:115-123 at effbe2151).
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			continue
		}
		x, err := p.p.Exchanges().Initiate(s, im.InteractionModelProtocolID, exchange.Options{
			AddressOverride: opts.AddressOverride, PeerAdditionalMrpDelay: &margin, OnClosing: slot.Close,
		})
		if err != nil {
			slot.Close()
		}
		if errors.Is(err, exchange.ErrSessionClosed) && !opts.RequireExistingSession {
			continue
		}
		return x, err
	}
}

func (p *peerProvider) PeerAddress() (exchange.PeerAddress, bool) { return p.p.Address(), true }

// MaximumPeerResponseTime is PeerExchangeProvider.maximumPeerResponseTime
// (PeerExchangeProvider.ts:146-156 at effbe2151): the peer counted active, its parameters only with
// includeSending.
//
// Over a TCP session it is the reliable channel's (MRP.ts:88-91, the
// provider's channelType, PeerExchangeProvider.ts:51-57).
func (p *peerProvider) MaximumPeerResponseTime(ept time.Duration, includeSending bool) time.Duration {
	if ept == 0 {
		ept = exchange.DefaultExpectedProcessingTime
	}
	if s := p.p.NewestSession(); s != nil && !s.UsesMRP() {
		return exchange.ReliableMaxPeerResponseTime(ept)
	}
	// Our own retransmissions carry the manager's local pad — matter.js
	// PeerExchangeProvider.ts:146-156 (W4-ctlim-07).
	mgr := p.p.Exchanges()
	local := exchange.IntervalsOf(mgr.LocalParameters())
	pad := mgr.LocalPad()
	if !includeSending {
		return exchange.MaxPeerResponseTime(nil, true, local, ept, pad)
	}
	peerIntervals := exchange.IntervalsOf(p.p.SessionParameters())
	return exchange.MaxPeerResponseTime(&peerIntervals, true, local, ept, pad)
}

// VerifyReachability is Peer.verifyReachability with reason
// "session-suspect" (ClientInteraction.ts:1183).
func (p *peerProvider) VerifyReachability(ctx context.Context) bool {
	ok, _ := p.p.VerifyReachability(ctx, peer.ReasonSessionSuspect)
	return ok
}

// MaxPathsPerInvoke is the peer's session parameters'
// (PeerExchangeProvider.ts:31-33 at effbe2151).
func (p *peerProvider) MaxPathsPerInvoke() int { return int(p.p.SessionParameters().MaxPathsPerInvoke) }

// Connect connects to the peer. Mirrors PeerExchangeProvider's override
// of connect (PeerExchangeProvider.ts:59-68 at effbe2151); the return
// without connecting when an existing session is required is this
// module's own — matter.js keeps that guard in initiateExchange (:79).
func (p *peerProvider) Connect(ctx context.Context, opts ExchangeOptions) error {
	if opts.RequireExistingSession {
		return nil
	}
	_, err := p.p.Connect(ctx, peer.ConnectOptions{
		ConnectionTimeout: opts.ConnectionTimeout, Network: opts.Network, AdditionalMrpDelay: opts.AdditionalMrpDelay,
		RequiredTransport: opts.RequiredTransport, PreferredTransport: opts.PreferredTransport,
	})
	return err
}

func (p *peerProvider) ReadPathsSupported() int      { return DefaultReadPathsSupported }
func (p *peerProvider) SubscribePathsSupported() int { return DefaultSubscribePathsSupported }
func (p *peerProvider) Session() *exchange.Session   { return p.p.NewestSession() }
func (p *peerProvider) Manager() *exchange.Manager   { return p.p.Exchanges() }
