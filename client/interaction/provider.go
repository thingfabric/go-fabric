// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/protocol/ExchangeProvider.ts (matter.js) — pin lifts are followed function by function.

package interaction

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/route"
)

// The paths a peer is taken to accept in one request when it does not state
// them in its CapabilityMinima, whose minimums these are. The values are matter.js's
// (packages/protocol/src/protocol/ExchangeProvider.ts:86-91 at 2fc8945be).
const (
	DefaultReadPathsSupported      = 9
	DefaultSubscribePathsSupported = 3
)

// ClientRequest is what every interaction request carries for its
// exchange — matter.js ClientRequest (action/client/ClientRequest.ts:13-102
// at 2fc8945be): the network profile, the MRP margin override and the
// address override. It is embedded in [ReadRequest], [SubscribeRequest],
// [WriteOptions] and [InvokeOptions].
type ClientRequest struct {
	// Network is [peer.ExchangeOptions].Network; "" is the interaction's
	// [Config].Network (ClientInteraction.ts:1275, :775).
	Network string
	// AdditionalMrpDelay is [peer.ExchangeOptions].AdditionalMrpDelay.
	AdditionalMrpDelay *time.Duration
	// AddressOverride is where this interaction's messages go in place of
	// the session's address, which stays what it is for every other exchange
	// — matter.js ClientRequest.addressOverride (ClientRequest.ts:34-40 at
	// 2fc8945be), passed to the exchange at ClientInteraction.ts:1279; it is
	// [peer.ExchangeOptions].AddressOverride. An invoke that carries one goes on
	// its own (ClientInteraction.ts:229).
	// The zero route is the session's.
	AddressOverride route.Route
	// LargeMessage makes the interaction run over TCP, for a request or an
	// answer that a UDP datagram has no room for. Without a TCP session it
	// connects one, and it fails when that fails; it does not fall back to UDP
	// as a mere preference does. peer.ErrTCPUnsupported says that the peer
	// announced TCP and refused it. nil and false are no requirement; an
	// invoke infers one from its commands for nil only
	// (ClientRequest.ts:84-101, ClientInteraction.ts:726-729 at 2fc8945be).
	LargeMessage *bool
	// RequireExistingSession runs the interaction only on a session that
	// exists when it starts: a peer without an active session fails it with
	// [peer.ErrNoSession] at once, where it would be connected first. A message
	// that nobody misses, such as a hint to a peer that is there, takes it. It
	// is [peer.ExchangeOptions].RequireExistingSession. A provider bound to one
	// session never establishes one, so it changes nothing there; an invoke
	// that carries it goes on its own; [Interaction.Subscribe] refuses it
	// with Sustain ([ErrMalformedRequest]), whose loop connects again after
	// each loss. Mirrors matter.js ClientRequest.requireExistingSession
	// (packages/protocol/src/action/client/ClientRequest.ts:42-55 at
	// 2fc8945be), passed to the exchange at ClientInteraction.ts:1280.
	RequireExistingSession bool
}

// large reports a large-message request.
func (r ClientRequest) large() bool { return r.LargeMessage != nil && *r.LargeMessage }

// exchangeOptions are the exchange options of the request: a large message
// requires TCP (ClientInteraction.ts:1260).
func (r ClientRequest) exchangeOptions() peer.ExchangeOptions {
	o := peer.ExchangeOptions{
		Network: r.Network, AdditionalMrpDelay: r.AdditionalMrpDelay, AddressOverride: r.AddressOverride,
		RequireExistingSession: r.RequireExistingSession,
	}
	if r.large() {
		tcp := route.TransportTCP
		o.RequiredTransport = &tcp
	}
	return o
}

// Provider gives an interaction its exchanges with one peer, and what the
// peer sets as limits to them. [SessionProvider] and [PeerProvider] are the
// two of this module.
type Provider interface {
	// InitiateExchange opens an exchange of the Interaction Model with the
	// peer.
	InitiateExchange(ctx context.Context, opts peer.ExchangeOptions) (*exchange.Exchange, error)
	// Connect connects to the peer ahead of an exchange, and does nothing
	// when that is done or opts wants an existing session. The interaction
	// calls it before it queues a command for a batch, as matter.js does
	// (packages/protocol/src/action/client/ClientInteraction.ts:765-770 at
	// 2fc8945be).
	Connect(ctx context.Context, opts peer.ExchangeOptions) error
	// VerifyReachability reports whether the peer answers, and has it
	// recovered when it does not.
	VerifyReachability(ctx context.Context) bool
	// Limits are the peer's limits as they are now.
	Limits() PeerLimits
	// PeerVersion is the profile of the Matter version the peer's data is
	// described in and its commands are read by, never nil.
	PeerVersion() *schema.VersionProfile
	// PeerAddress is the peer's address: of a PASE session one without a
	// fabric, which every PASE session shares; false on an unsecured session.
	// A report is matched to its subscription by this address and the
	// subscription id ([Subscriptions]), so on PASE sessions by the id alone.
	PeerAddress() (exchange.PeerAddress, bool)
	// Session is the session the next exchange would take; nil for none.
	Session() *exchange.Session
	// Manager is the exchange manager the sessions live on.
	Manager() *exchange.Manager
}

// PeerLimits are what a peer and the way to it allow.
type PeerLimits struct {
	// MaxPathsPerInvoke is the number of commands the peer takes in one
	// InvokeRequest; 0 is unknown, read as 1.
	MaxPathsPerInvoke int
	// ReadPaths and SubscribePaths are the numbers of paths the peer takes in
	// one request; 0 is [DefaultReadPathsSupported] and
	// [DefaultSubscribePathsSupported].
	ReadPaths, SubscribePaths int
	// ReliableTransport is a session over TCP or BTP, which repeats nothing
	// itself; the intervals then say nothing.
	ReliableTransport bool
	// Local and LocalPad are how this side repeats a message; Peer and
	// PeerActive how the peer does.
	Local, Peer exchange.Intervals
	LocalPad    exchange.Pad
	PeerActive  bool
}

// ResponseTime is the longest wait for the peer's answer to a message it
// processes for expected (0 is [exchange.DefaultExpectedProcessingTime]).
// With includeSending the time the peer needs to repeat its answer counts too.
func (l PeerLimits) ResponseTime(expected time.Duration, includeSending bool) time.Duration {
	if expected == 0 {
		expected = exchange.DefaultExpectedProcessingTime
	}
	switch {
	case l.ReliableTransport:
		return exchange.ReliableMaxPeerResponseTime(expected)
	case includeSending:
		return exchange.MaxPeerResponseTime(&l.Peer, l.PeerActive, l.Local, expected, l.LocalPad)
	}
	return exchange.MaxPeerResponseTime(nil, false, l.Local, expected, l.LocalPad)
}

// limitsOf are the limits of a peer with params, reached from mgr over s, its
// session or nil for none yet.
func limitsOf(mgr *exchange.Manager, s *exchange.Session, params sessionparams.Parameters, active bool) PeerLimits {
	return PeerLimits{
		MaxPathsPerInvoke: int(params.MaxPathsPerInvoke),
		ReliableTransport: s != nil && !s.UsesMRP(),
		Local:             exchange.IntervalsOf(mgr.LocalParameters()),
		LocalPad:          mgr.LocalPad(),
		Peer:              exchange.IntervalsOf(params),
		PeerActive:        active,
	}
}

// SessionProvider is the provider bound to session s of mgr: every exchange
// runs on it, and with its end the provider has no other. It takes no slot of
// a network profile, so of [peer.ExchangeOptions] only the address counts.
func SessionProvider(mgr *exchange.Manager, s *exchange.Session) Provider {
	return &sessionProvider{mgr: mgr, s: s}
}

type sessionProvider struct {
	mgr *exchange.Manager
	s   *exchange.Session
}

func (p *sessionProvider) InitiateExchange(_ context.Context, opts peer.ExchangeOptions) (*exchange.Exchange, error) {
	return p.mgr.Initiate(p.s, im.InteractionModelProtocolID, exchange.Options{AddressOverride: opts.AddressOverride})
}

func (p *sessionProvider) Connect(context.Context, peer.ExchangeOptions) error { return nil }

func (p *sessionProvider) VerifyReachability(context.Context) bool { return true }

func (p *sessionProvider) Limits() PeerLimits {
	return limitsOf(p.mgr, p.s, p.s.Parameters(), p.s.IsPeerActive())
}

// PeerAddress mirrors matter.js packages/protocol/src/protocol/
// ExchangeProvider.ts:160-164 at 2fc8945be (DedicatedChannelExchangeProvider.
// peerAddress): the address of every secure session, of a PASE session with no
// fabric (packages/protocol/src/session/NodeSession.ts:516-521, peerAddress).
func (p *sessionProvider) PeerAddress() (exchange.PeerAddress, bool) {
	if !p.s.IsSecure() {
		return exchange.PeerAddress{}, false
	}
	return exchange.PeerAddress{FabricIndex: p.s.FabricIndex(), NodeID: p.s.PeerNodeID()}, true
}

// PeerVersion is of the SpecificationVersion the session's parameters state:
// nothing else is known of the peer here.
func (p *sessionProvider) PeerVersion() *schema.VersionProfile {
	return schema.VersionProfileNearest(p.s.Parameters().SpecificationVersion)
}

func (p *sessionProvider) Session() *exchange.Session { return p.s }
func (p *sessionProvider) Manager() *exchange.Manager { return p.mgr }

// PeerProvider is the provider over peer p, whose exchanges are p's
// ([peer.Peer.OpenExchange]).
func PeerProvider(p *peer.Peer) Provider { return peerProvider{p} }

// ForPeer returns the interaction over peer p.
func ForPeer(p *peer.Peer, cfg Config) *Interaction { return Bind(PeerProvider(p), cfg) }

type peerProvider struct{ p *peer.Peer }

func (p peerProvider) InitiateExchange(ctx context.Context, opts peer.ExchangeOptions) (*exchange.Exchange, error) {
	return p.p.OpenExchange(ctx, im.InteractionModelProtocolID, opts)
}

func (p peerProvider) Connect(ctx context.Context, opts peer.ExchangeOptions) error {
	if opts.RequireExistingSession {
		return nil
	}
	_, err := p.p.Connect(ctx, opts.ConnectOptions())
	return err
}

func (p peerProvider) VerifyReachability(ctx context.Context) bool {
	ok, _ := p.p.VerifyReachability(ctx, peer.ReasonSessionSuspect)
	return ok
}

// Limits counts the peer as active, whatever its session says, as matter.js
// does (packages/protocol/src/peer/PeerExchangeProvider.ts:146-156 at
// 2fc8945be).
func (p peerProvider) Limits() PeerLimits {
	l := limitsOf(p.p.Exchanges(), p.p.NewestSession(), p.p.SessionParameters(), true)
	paths := p.p.PathLimits()
	l.ReadPaths, l.SubscribePaths = paths.Read, paths.Subscribe
	return l
}

func (p peerProvider) onSessionAdded(fn func()) (stop func()) {
	return p.p.OnSessionAdded(func(*exchange.Session) { fn() })
}

func (p peerProvider) PeerAddress() (exchange.PeerAddress, bool) { return p.p.Address(), true }
func (p peerProvider) PeerVersion() *schema.VersionProfile       { return p.p.Version() }
func (p peerProvider) Session() *exchange.Session                { return p.p.NewestSession() }
func (p peerProvider) Manager() *exchange.Manager                { return p.p.Exchanges() }
