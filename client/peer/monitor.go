// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/peer/PeerAddressMonitor.ts (matter.js) — pin lifts are followed function by function.

package peer

import (
	"context"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/netiface"
	"thingfabric.dev/go-fabric/transport/route"
)

// ReachabilityReason says why a peer's reachability is verified —
// matter.js ReachabilityReason (protocol/ExchangeProvider.ts).
type ReachabilityReason int

const (
	// ReasonAddressChange is a check after DNS-SD stopped naming the
	// session's address: the current address is probed, then the other
	// discovered ones.
	ReasonAddressChange ReachabilityReason = iota
	// ReasonSessionSuspect is a check after the session itself looked dead
	// (a subscription timed out, say): the probe cooldown is reset, the
	// current address is probed, then the other discovered ones. matter.js
	// probes the current address only (PeerAddressMonitor.ts:105-106 at
	// 2fc8945be); walking the alternates is this module's
	// (BD-Matter-SuspectProbeWalksAlternates).
	ReasonSessionSuspect
	// ReasonUnacknowledged is a check while a message waits for its
	// acknowledgement and DNS-SD names other addresses than the session's:
	// those are probed at once, without the stabilisation delay and the
	// cooldown, and the message follows the session to the one that answers. A
	// session none answers for is left as it is: the message's own
	// transmissions judge it. Ahead of matter.js, whose request fails first
	// (BD-Matter-UnacknowledgedRequestFollowsTheAddress).
	ReasonUnacknowledged
)

func (r ReachabilityReason) String() string {
	switch r {
	case ReasonSessionSuspect:
		return "session-suspect"
	case ReasonUnacknowledged:
		return "unacknowledged"
	default:
		return "address-change"
	}
}

// monitor watches whether the session's address is still one of the peer's:
// when discovery no longer names it, or the session looks dead, the peer is
// probed, and the session moves to an address that answers or is given up.
// matter.js's PeerAddressMonitor does the same
// (packages/protocol/src/peer/PeerAddressMonitor.ts:43-293 at 2fc8945be).
// Unlike it, a session-suspect run walks the discovered alternates too
// (ReasonSessionSuspect), and both runs walk them with the proven host's
// addresses first (orderForPeer).
type monitor struct {
	p     *Peer
	delay time.Duration
	min   time.Duration
	max   time.Duration

	// mu guards closed, fibCurr, fibPrev, lastProbeAt, running, timer,
	// unackedAt, askedAt and skipCause.
	mu          sync.Mutex
	timer       clock.Timer
	running     *monitorRun
	closed      bool
	lastProbeAt time.Time
	fibPrev     time.Duration
	fibCurr     time.Duration
	// unackedAt is when the last ReasonUnacknowledged run began.
	unackedAt time.Time
	// askedAt is when DNS-SD was last asked for the peer's addresses because a
	// message waited for its acknowledgement and none was known.
	askedAt time.Time
	// skipCause is why the last address check led to no probe.
	skipCause string
}

// monitorRun is one verification other callers join.
type monitorRun struct {
	done   chan struct{}
	ok     bool
	reason ReachabilityReason
}

// addressMonitor is the peer's monitor, created on first use with the
// set's timing (Peer.ts:594-605).
func (p *Peer) addressMonitor() *monitor {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.monitor == nil {
		t := p.set.Timing()
		p.monitor = &monitor{
			p:     p,
			delay: t.AddressChangeStabilizationDelay,
			min:   t.AddressChangeProbeCooldown.Min,
			max:   t.AddressChangeProbeCooldown.Max,
		}
	}
	return p.monitor
}

// scheduleAddressCheck schedules the monitor's check (Peer.ts:137-138).
func (p *Peer) scheduleAddressCheck() { p.addressMonitor().schedule() }

// VerifyReachability verifies the peer is reachable, driving recovery:
// false at once without a live session; otherwise the monitor's run,
// which concurrent callers join (Peer.ts:607-617). It reports whether the
// session is usable afterwards; the error is ctx's when ctx ended first —
// the run goes on for the others.
func (p *Peer) VerifyReachability(ctx context.Context, reason ReachabilityReason) (bool, error) {
	if !p.HasSession() {
		return false, nil
	}
	return p.addressMonitor().verify(ctx, reason)
}

// checkUnanswered starts a [ReasonUnacknowledged] run when a message of the
// newest session waits for its acknowledgement ([exchange.Session.Unanswered])
// and discovery names other
// addresses than the session's. A retransmission and a change of the service
// each ask for it: whichever comes second finds both. DNS-SD is not
// authenticated, so a peer gets one such run per stabilisation delay, and none
// beside another run, which probes itself.
//
// The records of a peer nobody asked for are gone from the cache after their
// time to live. Then the peer's name is asked for, as often as a run may begin,
// and the answer comes back here as a change of the service.
func (p *Peer) checkUnanswered() {
	s := p.NewestSession()
	if s == nil || s.Transport() != route.TransportUDP || !s.Unanswered() || p.icdAwaited() {
		return
	}
	m, discovered := p.addressMonitor(), unicastDestinations(p.discovered())
	switch {
	case len(discovered) == 0:
		if m.due(&m.askedAt) {
			ctx, cancel := clock.WithTimeout(p.ctx, p.set.clock, m.delay)
			defer cancel()
			_, _ = p.service.Resolve(ctx)
		}
	case !namesAddress(discovered, sessionAddress(s)) && m.due(&m.unackedAt):
		_, _ = m.verify(p.ctx, ReasonUnacknowledged)
	}
}

// due reports whether no run is in flight and the stabilisation delay passed
// since *last, one of the monitor's times, and sets it to now if so.
func (m *monitor) due(last *time.Time) bool {
	now := m.p.set.clock.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.running != nil || !last.IsZero() && now.Sub(*last) < m.delay {
		return false
	}
	*last = now
	return true
}

// sessionAddress is the address of s, its zone an interface's name as discovery's
// addresses have it.
func sessionAddress(s *exchange.Session) netip.AddrPort {
	at := s.Route().AddrPort()
	return netip.AddrPortFrom(netiface.Named(at.Addr()), at.Port())
}

// namesAddress reports whether at is one of discovered.
func namesAddress(discovered []discovery.Address, at netip.AddrPort) bool {
	return slices.ContainsFunc(discovered, func(a discovery.Address) bool { return a.AddrPort() == at })
}

// schedule restarts the stabilisation timer when the peer has a live
// session, so a burst of changes is checked once (PeerAddressMonitor.ts:74-84).
func (m *monitor) schedule() {
	if !m.p.HasSession() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	if m.timer != nil {
		m.timer.Stop()
	}
	m.timer = m.p.set.clock.AfterFunc(m.delay, func() {
		m.p.goWork(func() { _, _ = m.verify(m.p.ctx, ReasonAddressChange) })
	})
}

// stop stops the timer; a run in flight goes on.
func (m *monitor) stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.timer != nil {
		m.timer.Stop()
	}
}

// close stops the timer for good and waits for a run in flight; the peer's
// context has ended, so the run unwinds promptly.
func (m *monitor) close() {
	m.mu.Lock()
	m.closed = true
	if m.timer != nil {
		m.timer.Stop()
	}
	r := m.running
	m.mu.Unlock()
	if r != nil {
		<-r.done
	}
}

// verify runs the verification or joins the one in flight; only an
// address-change run re-arms the timer afterwards: a change that came
// meanwhile is looked at then.
//
// A session-suspect check never takes an address-change run's result,
// which may come without any probe (the address still discovered, or
// within the cooldown): it waits for that run and then runs or joins a
// session-suspect one. Runs of one reason coalesce, and an address-change
// check joins a suspect run, which always probes. An unacknowledged run gives
// no verdict on the session's address, so a check of another reason waits for
// it too. Ahead of matter.js,
// which hands every caller the run in flight whatever its reason
// (packages/protocol/src/peer/PeerAddressMonitor.ts:110-127 at 2fc8945be); the rule is this
// module's.
func (m *monitor) verify(ctx context.Context, reason ReachabilityReason) (bool, error) {
	m.mu.Lock()
	r := m.running
	for r != nil && r.reason != reason && r.reason != ReasonSessionSuspect {
		m.mu.Unlock()
		select {
		case <-r.done:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		m.mu.Lock()
		r = m.running
	}
	if r == nil {
		r = &monitorRun{done: make(chan struct{}), reason: reason}
		m.running = r
		go func() { //nolint:contextcheck // the run's chain reaches Peer.save, the peer's detached descriptor save on context.Background (Close waits for it)
			ok := m.run(reason)
			m.mu.Lock()
			m.running = nil
			m.mu.Unlock()
			r.ok = ok
			close(r.done)
			if reason == ReasonAddressChange {
				m.schedule()
			}
		}()
	}
	m.mu.Unlock()
	select {
	case <-r.done:
		return r.ok, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// run is one verification; true means that the session is usable. A session
// that moved is told as [Set.OnSessionMigrated], whose observer renews the
// subscriptions: the peer would go on reporting to where it knew us.
func (m *monitor) run(reason ReachabilityReason) bool {
	p := m.p
	ctx := p.ctx
	s := p.NewestSession()
	if s == nil {
		return false
	}
	if s.Transport() == route.TransportTCP {
		// A TCP session is evicted when its connection drops: probing is
		// moot (PeerAddressMonitor.ts:137-141 at 2fc8945be).
		return true
	}
	current := sessionAddress(s)
	discovered := unicastDestinations(p.discovered())
	log := p.log.With(slog.String("reason", reason.String()), slog.String("address", current.String()))
	if p.icdAwaited() {
		adoptICDAddress(p, s, current, discovered, log)
		return true
	}
	if reason == ReasonSessionSuspect {
		m.resetBackoff()
	}
	if reason == ReasonAddressChange && !m.addressGone(s, current, discovered, log) {
		return true
	}
	mgr := p.set.ctx.Exchanges
	probeNetwork, margin := probeNetworkOf(p)
	if reason == ReasonUnacknowledged {
		if namesAddress(discovered, current) {
			return true
		}
		log.InfoContext(ctx, "matter.controller.peer.address_gone_probing")
		migrated, _ := m.walkAlternates(s, reason, current, discovered, log, probeNetwork, &margin)
		if migrated {
			p.reachabilityVerified(reason, true, s.Route().String())
		}
		return migrated
	}
	if probe(ctx, mgr, s, route.Route{}, log, probeNetwork, &margin) {
		if reason == ReasonAddressChange {
			m.advanceBackoff()
		}
		p.reachabilityVerified(reason, true, current.String())
		return true
	}
	if migrated, ended := m.walkAlternates(s, reason, current, discovered, log, probeNetwork, &margin); ended || migrated {
		if migrated {
			p.reachabilityVerified(reason, true, s.Route().String())
		}
		return migrated
	}
	if reason == ReasonAddressChange {
		// A suspect run reset the backoff before its probes.
		m.resetBackoff()
	}
	if ctx.Err() != nil {
		return false
	}
	log.InfoContext(ctx, "matter.controller.peer.all_probes_failed")
	s.HandlePeerLoss(&exchange.PeerUnresponsiveError{})
	p.reachabilityVerified(reason, false, "")
	return false
}

// addressGone reports whether an address change calls for a probe of s: the
// session's address is not among the discovered ones, and the last sign of life
// is older than the cooldown. A debug line says why a check ends here, once for
// checks in a row that end for the same reason.
func (m *monitor) addressGone(s *exchange.Session, current netip.AddrPort, discovered []discovery.Address, log *slog.Logger) bool {
	ctx := m.p.ctx
	skipped := func(cause string, attrs ...slog.Attr) bool {
		m.mu.Lock()
		again := m.skipCause == cause
		m.skipCause = cause
		m.mu.Unlock()
		if again {
			return false
		}
		log.LogAttrs(ctx, slog.LevelDebug, "matter.controller.peer.address_check_skipped", append(attrs, slog.String("cause", cause))...)
		return false
	}
	if len(discovered) == 0 {
		return skipped("no address discovered")
	}
	if namesAddress(discovered, current) {
		return skipped("address still discovered")
	}
	now := m.p.set.clock.Now()
	m.mu.Lock()
	lastKnownGood := m.lastProbeAt
	if at := s.ActiveTimestamp(); at.After(lastKnownGood) {
		lastKnownGood = at
	}
	cooldown := m.cooldownLocked()
	recent := !lastKnownGood.IsZero() && now.Sub(lastKnownGood) < cooldown
	if !recent {
		m.lastProbeAt, m.skipCause = now, ""
	}
	m.mu.Unlock()
	if recent {
		return skipped("heard from lately", slog.Duration("age", now.Sub(lastKnownGood)), slog.Duration("cooldown", cooldown))
	}
	log.InfoContext(ctx, "matter.controller.peer.address_gone_probing")
	return true
}

// walkAlternates probes the discovered addresses other than current and
// migrates s to the first that answers: migrated then; ended when the
// peer's context ended first.
//
// Both reasons walk the alternates, the proven host's addresses first,
// as the connection tries them (orderForPeer). matter.js walks them on
// an address change only
// (packages/protocol/src/peer/PeerAddressMonitor.ts:219-221 at 2fc8945be). Here a suspect
// session is migrated to an alternate that answers before it is given
// up, and what waits for its acknowledgement goes there at once
// (BD-Matter-UnacknowledgedRequestFollowsTheAddress): the reconnect that follows HandlePeerLoss costs a Thread node a
// minute or more (issue 478), a probe one small exchange per address.
func (m *monitor) walkAlternates(s *exchange.Session, reason ReachabilityReason, current netip.AddrPort, discovered []discovery.Address, log *slog.Logger, probeNetwork *NetworkProfile, margin *time.Duration) (migrated, ended bool) {
	p := m.p
	ctx := p.ctx
	mgr := p.set.ctx.Exchanges
	for _, a := range orderForPeer(p, discovered) {
		if ctx.Err() != nil {
			return false, true
		}
		if a.AddrPort() == current {
			continue
		}
		if probe(ctx, mgr, s, route.UDP(a.AddrPort()), log, probeNetwork, margin) {
			if reason == ReasonUnacknowledged && !s.Unanswered() {
				return false, false // the session's address answered after all
			}
			log.InfoContext(ctx, "matter.controller.peer.session_migrated", slog.String("to", a.String()))
			s.SetRoute(route.UDP(a.AddrPort()))
			p.followAddress(s)
			s.RetransmitPending()
			p.set.events.sessionMigrated.Emit(p.set.log, observerPanic, "session_migrated", p.address)
			m.resetBackoff()
			return true, false
		}
	}
	return false, false
}

// reachabilityVerified tells the observers a run's verdict
// ([Peer.OnReachabilityVerified]); the monitor holds no lock here.
func (p *Peer) reachabilityVerified(reason ReachabilityReason, ok bool, address string) {
	p.events.reachabilityVerified.Emit(p.log, observerPanic, "reachability_verified", Reachability{Reason: reason, OK: ok, Address: address})
}

// probeNetworkOf is the network a probe of p goes out on — the medium
// profile's probe sub-profile, else the profile itself
// (PeerAddressMonitor.ts:202-203) — with the medium's messaging margin
// (PeerExchangeProvider.ts:87-89).
func probeNetworkOf(p *Peer) (*NetworkProfile, time.Duration) {
	network := p.Network()
	margin := network.Margins.Messaging
	if network.ProbeAddress != nil {
		return network.ProbeAddress, margin
	}
	return network, margin
}

// cooldownLocked is how long after the last sign of life an address change
// leads to no probe.
func (m *monitor) cooldownLocked() time.Duration {
	if m.fibCurr != 0 {
		return m.fibCurr
	}
	return m.min
}

// advanceBackoff lengthens the cooldown after a probe that was answered: the
// minimum twice, then each the sum of the two before it, up to the maximum.
// An address that keeps leaving discovery and keeps answering is asked less
// and less.
func (m *monitor) advanceBackoff() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fibCurr == 0 {
		m.fibPrev, m.fibCurr = m.min, m.min
	} else {
		m.fibPrev, m.fibCurr = m.fibCurr, min(m.fibPrev+m.fibCurr, m.max)
	}
	return m.fibCurr
}

// resetBackoff forgets the answered probes: the next address change is probed
// at once.
func (m *monitor) resetBackoff() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fibPrev, m.fibCurr = 0, 0
	m.lastProbeAt = time.Time{}
}

// unicastDestinations is discovered without the addresses that cannot be
// the destination of a datagram to one host (unicastDestination): the
// filter the connection applies to a discovered address
// (addAddressLocked), since any host on the link can send the record that
// names one. The monitor neither adopts nor probes such an address, and a
// set of only such addresses is one that names none.
func unicastDestinations(discovered []discovery.Address) []discovery.Address {
	out := discovered[:0:0]
	for _, a := range discovered {
		if unicastDestination(a.IP) {
			out = append(out, a)
		}
	}
	return out
}

// adoptICDAddress stands in for the probes of a LIT ICD that sleeps: silence
// from it means nothing, and would end a session that is well. When discovery
// no longer names the session's address, the session moves to a discovered
// one unasked, of the same IP family if there is one, because that family
// worked (packages/protocol/src/peer/PeerAddressMonitor.ts:143-172 at
// 2fc8945be).
func adoptICDAddress(p *Peer, s *exchange.Session, current netip.AddrPort, discovered []discovery.Address, log *slog.Logger) {
	if len(discovered) == 0 {
		return
	}
	for _, a := range discovered {
		if a.AddrPort() == current {
			return
		}
	}
	next := discovered[0]
	for _, a := range discovered {
		if a.IP.Is4() == current.Addr().Is4() {
			next = a
			break
		}
	}
	log.Info("matter.controller.peer.icd_address_adopted", slog.String("to", next.String()))
	s.SetRoute(route.UDP(next.AddrPort()))
	p.followAddress(s)
}
