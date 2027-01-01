// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/peer/NetworkProfile.ts (matter.js) — pin lifts are followed function by function.

package peer

import (
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
)

// Network profiles. Peers on one network share its limits: how many
// exchanges run at once and how far apart they begin (a [Semaphore]), and
// what is added to the MRP backoff for the latency of the medium. A peer's
// medium chooses its profile ([NetworkProfiles.ForPeer]), or an interaction
// names one ([NetworkProfiles.Select]); a profile may have a sub-profile for
// CASE establishment and one for address probes. The profiles, their values
// and the choice are matter.js's
// (packages/protocol/src/peer/NetworkProfile.ts at 2fc8945be).

// ErrUnknownNetworkProfile is a profile id neither configured nor a
// template.
var ErrUnknownNetworkProfile = errors.New("peer: unknown network profile")

// UnlimitedExchanges is the exchange limit of an unthrottled profile.
const UnlimitedExchanges = math.MaxInt

// The template ids. "thread:<channel>" is a profile ForPeer derives from the
// thread template.
const (
	NetworkFast         = "fast"
	NetworkWiFi         = "wifi"
	NetworkThread       = "thread"
	NetworkConservative = "conservative"
	NetworkUnknown      = "unknown"
	NetworkUnlimited    = "unlimited"
	NetworkICDLit       = "icdLit"
)

// PerNetwork is a value for each standard profile: Fast for Ethernet, WiFi
// with Fast's concurrency and a margin for Wi-Fi power save, Thread per
// channel, Conservative the base of constrained networks, Unknown for a peer
// whose medium is unknown, Unlimited only when an interaction names it,
// ICDLit the unthrottled profile of an await-mode LIT ICD's interactions
// (its MRP margin stays the medium's).
type PerNetwork[T any] struct {
	Fast, WiFi, Thread, Conservative, Unknown, Unlimited, ICDLit T
}

// Templates are the limits of the standard profiles.
type Templates = PerNetwork[Limits]

// ProfilesConfig changes the templates; the zero value leaves them as they
// are.
type ProfilesConfig = PerNetwork[ProfileOverride]

// all are the values by template id: the one table of the ids.
func (p *PerNetwork[T]) all() iter.Seq2[string, *T] {
	return func(yield func(string, *T) bool) {
		_ = yield(NetworkFast, &p.Fast) &&
			yield(NetworkWiFi, &p.WiFi) &&
			yield(NetworkThread, &p.Thread) &&
			yield(NetworkConservative, &p.Conservative) &&
			yield(NetworkUnknown, &p.Unknown) &&
			yield(NetworkUnlimited, &p.Unlimited) &&
			yield(NetworkICDLit, &p.ICDLit)
	}
}

// of is the value of the template id, nil for another id.
func (p *PerNetwork[T]) of(id string) *T {
	for name, v := range p.all() {
		if name == id {
			return v
		}
	}
	return nil
}

// Setting is a value that is given or left to whatever it would replace.
// The zero value is left; [To] gives one.
type Setting[T any] struct {
	value T
	given bool
}

// To is the setting v.
func To[T any](v T) Setting[T] { return Setting[T]{value: v, given: true} }

// Get is the setting's value and whether one is given.
func (s Setting[T]) Get() (value T, given bool) { return s.value, s.given }

// Or is the setting's value, other when it is left.
func (s Setting[T]) Or(other T) T {
	if s.given {
		return s.value
	}
	return other
}

// orElse is s, other when s is left.
func (s Setting[T]) orElse(other Setting[T]) Setting[T] {
	if s.given {
		return s
	}
	return other
}

// ConcreteLimits throttle one profile.
type ConcreteLimits struct {
	// Exchanges is the number of concurrent exchanges (below 1 is 1;
	// [UnlimitedExchanges] for none).
	Exchanges int
	// Delay is the cooldown between new exchanges; 0 is none.
	Delay time.Duration
	// Timeout releases an exchange's slot after this long in any case; 0
	// is none.
	Timeout time.Duration
	// AdditionalMrpDelay is the profile's MRP retransmission margin; left,
	// it is the parent profile's, and 0 without one.
	AdditionalMrpDelay Setting[time.Duration]
}

// Limits are a profile's limits with its BDX margin and its sub-profiles.
type Limits struct {
	ConcreteLimits
	// BDXAdditionalMrpDelay is the margin of bulk transfer exchanges; left,
	// it is AdditionalMrpDelay. More than about 7 s changes nothing: the
	// interval of a BDX retransmission has a cap.
	BDXAdditionalMrpDelay Setting[time.Duration]
	// Connect limits CASE session establishment; left, the profile's limits
	// do.
	Connect Setting[ConcreteLimits]
	// ProbeAddress limits address probe reads; left, the profile's limits
	// do.
	ProbeAddress Setting[ConcreteLimits]
}

// LimitsOverride changes the limits it gives and leaves the others.
type LimitsOverride struct {
	Exchanges                          Setting[int]
	Delay, Timeout, AdditionalMrpDelay Setting[time.Duration]
}

// ProfileOverride is a [LimitsOverride] of a profile, its BDX margin and its
// sub-profiles. A sub-profile the template lacks is made when anything of it
// is given.
type ProfileOverride struct {
	LimitsOverride
	BDXAdditionalMrpDelay Setting[time.Duration]
	Connect, ProbeAddress LimitsOverride
}

// over is c with the values o gives.
func (o LimitsOverride) over(c ConcreteLimits) ConcreteLimits {
	return ConcreteLimits{
		Exchanges:          o.Exchanges.Or(c.Exchanges),
		Delay:              o.Delay.Or(c.Delay),
		Timeout:            o.Timeout.Or(c.Timeout),
		AdditionalMrpDelay: o.AdditionalMrpDelay.orElse(c.AdditionalMrpDelay),
	}
}

// overSub is the sub-profile c with the values o gives.
func (o LimitsOverride) overSub(c Setting[ConcreteLimits]) Setting[ConcreteLimits] {
	if o == (LimitsOverride{}) {
		return c
	}
	return To(o.over(c.Or(ConcreteLimits{})))
}

// over is l with the values o gives.
func (o *ProfileOverride) over(l *Limits) Limits {
	return Limits{
		ConcreteLimits:        o.LimitsOverride.over(l.ConcreteLimits),
		BDXAdditionalMrpDelay: o.BDXAdditionalMrpDelay.orElse(l.BDXAdditionalMrpDelay),
		Connect:               o.Connect.overSub(l.Connect),
		ProbeAddress:          o.ProbeAddress.overSub(l.ProbeAddress),
	}
}

// ConservativeLimits are the limits of a constrained network: 4 exchanges
// 100 ms apart, a 1.5 s MRP margin, CASE establishment 4 at a time each
// released after 10 s, address probes 2 at a time released after 15 s.
func ConservativeLimits() Limits {
	return Limits{
		ConcreteLimits: ConcreteLimits{Exchanges: 4, Delay: 100 * time.Millisecond, AdditionalMrpDelay: To(1500 * time.Millisecond)},
		Connect:        To(ConcreteLimits{Exchanges: 4, Timeout: 10 * time.Second}),
		ProbeAddress:   To(ConcreteLimits{Exchanges: 2, Timeout: 15 * time.Second}),
	}
}

// fastExchanges is how many exchanges, and how many connection processes, run at
// once on Ethernet and on Wi-Fi. A connection process holds its place until it has
// a session: no limit of its own releases it.
const fastExchanges = 200

// DefaultTemplates are the default limits: unlimited and icdLit unthrottled
// without a margin, fast 200 exchanges without one, wifi 200 with 1 s, and
// thread, conservative and unknown the conservative limits.
func DefaultTemplates() Templates {
	plain := func(exchanges int, margin time.Duration) Limits {
		return Limits{ConcreteLimits: ConcreteLimits{Exchanges: exchanges, AdditionalMrpDelay: To(margin)}}
	}
	return Templates{
		Unlimited:    plain(UnlimitedExchanges, 0),
		ICDLit:       plain(UnlimitedExchanges, 0),
		Fast:         plain(fastExchanges, 0),
		WiFi:         plain(fastExchanges, time.Second),
		Thread:       ConservativeLimits(),
		Conservative: ConservativeLimits(),
		Unknown:      ConservativeLimits(),
	}
}

// NetworkProfile is one profile: its throttle and its MRP margins, with the
// connect and probe sub-profiles when its limits name them.
type NetworkProfile struct {
	// ID is the profile's id ("fast", "thread:15", "unknown:connect", …).
	ID string
	// Semaphore throttles the profile's exchanges.
	Semaphore *Semaphore
	// Margins are the profile's MRP margins by traffic class.
	Margins exchange.Margins
	// Connect and ProbeAddress are the sub-profiles; nil is none.
	Connect, ProbeAddress *NetworkProfile
}

// NetworkProfiles is the set of profiles of a [Set]. It is safe for
// concurrent use.
type NetworkProfiles struct {
	clock clock.Clock
	log   *slog.Logger

	mu       sync.Mutex
	networks map[string]*NetworkProfile
	defaults Templates
}

// NewNetworkProfiles returns the profiles over templates (nil is
// [DefaultTemplates]) on clk (nil is the system clock).
func NewNetworkProfiles(clk clock.Clock, templates *Templates, log *slog.Logger) *NetworkProfiles {
	t := DefaultTemplates()
	if templates != nil {
		t = *templates
	}
	if log == nil {
		log = slog.Default()
	}
	return &NetworkProfiles{clock: clock.Or(clk), log: log, networks: map[string]*NetworkProfile{}, defaults: t}
}

// SetDefaults changes the templates by cfg; a later call changes what an
// earlier one left. The configured profiles go, for they came of the
// templates before.
func (n *NetworkProfiles) SetDefaults(cfg ProfilesConfig) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.networks = map[string]*NetworkProfile{}
	for id, o := range cfg.all() {
		t := n.defaults.of(id)
		*t = o.over(t)
	}
}

// Select is the profile id names, or the peer's medium profile when id is "".
func (n *NetworkProfiles) Select(p *Peer, id string) (*NetworkProfile, error) {
	if id != "" {
		return n.Get(id)
	}
	return n.ForPeer(p), nil
}

// Get is the profile id: one configured before, else a template's; any other
// id is [ErrUnknownNetworkProfile].
func (n *NetworkProfiles) Get(id string) (*NetworkProfile, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if p, ok := n.networks[id]; ok {
		return p, nil
	}
	t := n.defaults.of(id)
	if t == nil {
		return nil, fmt.Errorf("%w: network profile %s is not configured", ErrUnknownNetworkProfile, id)
	}
	return n.configureLocked(id, *t, 0), nil
}

// Configure builds and registers profile id from limits. Its margin is the
// limits' (0 when left), its BDX margin the limits' BDX margin, else its
// margin; its connect and probe sub-profiles inherit its margin.
func (n *NetworkProfiles) Configure(id string, limits Limits) *NetworkProfile {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.configureLocked(id, limits, 0)
}

// configureLocked is Configure for a profile whose parent has the margin
// inherited.
func (n *NetworkProfiles) configureLocked(id string, limits Limits, inherited time.Duration) *NetworkProfile {
	delay := limits.AdditionalMrpDelay.Or(inherited)
	p := &NetworkProfile{
		ID:        id,
		Semaphore: NewSemaphore(n.clock, limits.Exchanges, limits.Delay, limits.Timeout),
		Margins:   exchange.Margins{Messaging: delay, BDX: limits.BDXAdditionalMrpDelay.Or(delay)},
	}
	if limits.Connect.given {
		p.Connect = n.configureLocked(id+":connect", Limits{ConcreteLimits: limits.Connect.value}, delay)
	}
	if limits.ProbeAddress.given {
		p.ProbeAddress = n.configureLocked(id+":probe", Limits{ConcreteLimits: limits.ProbeAddress.value}, delay)
	}
	n.log.Debug("matter.controller.network.configure", slog.String("profile", id), slog.Int("exchanges", limits.Exchanges),
		slog.Duration("delay", limits.Delay), slog.Duration("additional_mrp_delay", delay))
	n.networks[id] = p
	return p
}

// Medium is the part of a peer's physical properties that selects its
// profile, read from its attributes ([Peer.SetMedium]).
type Medium struct {
	Thread, WiFi, Ethernet NetworkInterface
	// RootEndpointServers is the length of the root endpoint's ServerList.
	RootEndpointServers int
	// ThreadChannel is the Thread channel; 0 is unknown.
	ThreadChannel uint16
}

// NetworkInterface is what is known of a peer's interface to one kind of
// network.
type NetworkInterface struct {
	// Supported: the peer has one.
	Supported bool
	Link      LinkState
}

// LinkState is whether an interface is operational.
type LinkState uint8

// Link states. LinkUnknown, the zero value, is a peer that did not say.
const (
	LinkUnknown LinkState = iota
	LinkDown
	LinkUp
)

// ForPeer is the profile of p's medium: a peer whose medium is unknown
// "unknown"; an active (or, without data, a supporting) Thread interface
// "thread:<channel>", or "thread" without a channel; an active Wi-Fi
// interface, or a Wi-Fi-capable peer without medium data, "wifi"; Ethernet
// support, or none of the three but a root server list (other means), "fast";
// "unknown" otherwise. matter.js has a "group" profile beside them, for its
// group peers; this module has no group peers in the set.
func (n *NetworkProfiles) ForPeer(p *Peer) *NetworkProfile {
	var m *Medium
	if p != nil {
		m = p.medium()
	}
	return n.ForMedium(m)
}

// ForMedium is [NetworkProfiles.ForPeer] for a medium; nil is unknown.
func (n *NetworkProfiles) ForMedium(m *Medium) *NetworkProfile {
	n.mu.Lock()
	defer n.mu.Unlock()
	id, limits := NetworkUnknown, n.defaults.Unknown
	switch {
	case m == nil:
	case m.Thread.Link == LinkUp || (m.Thread.Link == LinkUnknown && m.Thread.Supported):
		id, limits = NetworkThread, n.defaults.Thread
		if m.ThreadChannel != 0 {
			id = NetworkThread + ":" + strconv.Itoa(int(m.ThreadChannel))
		}
	case m.WiFi.Link == LinkUp || (m.WiFi.Link == LinkUnknown && m.Ethernet.Link == LinkUnknown && m.WiFi.Supported):
		id, limits = NetworkWiFi, n.defaults.WiFi
	case m.Ethernet.Supported || (!m.WiFi.Supported && !m.Thread.Supported && m.RootEndpointServers > 0):
		id, limits = NetworkFast, n.defaults.Fast
	}
	if p, ok := n.networks[id]; ok {
		return p
	}
	return n.configureLocked(id, limits, 0)
}
