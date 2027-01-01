// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/peer/Peer.ts (matter.js) — pin lifts are followed function by function.

package peer

import (
	"context"
	"log/slog"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/route"
)

// Peer is a node on one of our fabrics: its descriptor, its sessions, its
// operational DNS-SD service and the work that keeps a session to it. It
// is matter.js Peer (packages/protocol/src/peer/Peer.ts:64-690 at
// 2fc8945be) without the client interaction; of BasicInformation it takes the
// SpecificationVersion ([Peer.SetSpecificationVersion]), of its physical
// properties the medium ([Peer.SetMedium]) its network profile is selected by.
// It is safe for concurrent use.
type Peer struct {
	set     *Set
	address exchange.PeerAddress
	service *discovery.Service
	status  *discovery.Status
	log     *slog.Logger

	// ctx is matter.js Peer.#abort (Peer.ts:74): Close cancels it, and with
	// it the observers, the connection process and the address monitor.
	ctx     context.Context
	cancel  context.CancelFunc
	workers sync.WaitGroup

	// mu guards closed, desc, saving, resave, sessions and workers.
	mu       sync.Mutex
	desc     Descriptor
	sessions []*exchange.Session
	// saving is set while the peer's one save worker runs; resave records
	// a change made after that worker took its copy (changedLocked).
	saving                bool
	resave                bool
	closed                bool
	connecting            *connection
	connectionInitiatedAt time.Time
	monitor               *monitor

	// events are the peer's observers (observer.go).
	events peerEvents
	// announced is set, under mu, once the set's peer-added observers
	// returned for the peer ([Set.OnPeerAdded]) and the sessions added
	// meanwhile were announced; until then addSession takes a session into
	// the peer's state at once and leaves its announcement in
	// pendingAdded, which [Peer.announce] delivers in order.
	announced    bool
	pendingAdded []pendingSession

	// icdAwait reports a sleeping LIT ICD peer the controller awaits
	// (SetICDAwait); nil for a peer that is no registered ICD.
	icdAwait atomic.Pointer[func() bool]
	// litOperating reports the peer's physical property
	// isLongIdleTimeOperating (SetLongIdleTimeOperating).
	litOperating atomic.Pointer[func() bool]
	// mediumOf reports the peer's network medium (SetMedium).
	mediumOf atomic.Pointer[func() Medium]
	// pathLimitsOf reports what the peer states of itself (SetPathLimits).
	pathLimitsOf atomic.Pointer[func() PathLimits]
	// statedVersion reports the SpecificationVersion of the peer's
	// BasicInformation (SetSpecificationVersion).
	statedVersion atomic.Pointer[func() uint32]
	// preferTCP is the TCP transport preference (SetTransportPreference),
	// guarded by mu.
	preferTCP bool
	// busyUntil is the deadline the peer's last Busy answer set
	// (holdBusy), guarded by mu; zero when none holds.
	busyUntil time.Time
}

// holdBusy holds every Sigma1 to the peer for d from now: the peer
// answered an attempt at its proven address with Busy, d the minimum wait
// it asked for (connection.holdBusyAt). A later deadline replaces an
// earlier one, never the other way round; a session clears it
// (addSession), and a Busy handled while the peer has a session holds
// nothing. It does not depend on Timing.ProvenAddressRetention.
//
// matter.js holds every new Sigma1 of the connection process the same way
// (peerBusyUntil, packages/protocol/src/peer/PeerConnection.ts:176,
// :536-545 at 2fc8945be), but its deadline is a local of one process. Here
// it lives on the Peer, across connection processes, until it passes or a
// session is added (issue 507: a border router's SRV flipping a Thread
// node's addresses in and out of discovery while the node answered Busy).
// The node's Busy is the node's, not the address's or the process's
// (notes/parity/by_design.md, BD-Matter-PeerBusyDeadline).
func (p *Peer) holdBusy(d time.Duration) {
	if d <= 0 {
		return
	}
	until := p.set.clock.Now().Add(d)
	p.mu.Lock()
	defer p.mu.Unlock()
	// A Busy a parallel attempt handled after a session came up is stale.
	if len(p.sessions) > 0 {
		return
	}
	if until.After(p.busyUntil) {
		p.busyUntil = until
	}
}

// provenAddress reports whether a is the address a session proved to be
// the node's: its operational address. A Busy status report
// arrives before CASE, unauthenticated, so only one received there is the
// node's and holds the peer (holdBusy); one from another address — a
// foreign SRV target's (issue 507), or another address of the node's own
// host, whose AAAA record any host on the link can announce — holds only
// its attempt.
func (p *Peer) provenAddress(a discovery.Address) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	op := p.desc.OperationalAddress
	if op == nil {
		return false
	}
	return addressOf(op).AddrPort() == a.AddrPort()
}

// busyRemaining is how long the peer's Busy deadline still holds, zero or
// negative when none does.
func (p *Peer) busyRemaining() time.Duration {
	p.mu.Lock()
	until := p.busyUntil
	p.mu.Unlock()
	if until.IsZero() {
		return 0
	}
	return until.Sub(p.set.clock.Now())
}

// SetMedium sets the report of the peer's network medium, the physical
// properties its network profile is selected by — matter.js
// Peer.physicalProperties, which the client node sets
// (packages/node/src/behavior/system/network/NetworkClient.ts:71 at
// 2fc8945be). nil removes it: the peer's medium is unknown.
func (p *Peer) SetMedium(fn func() Medium) {
	if fn == nil {
		p.mediumOf.Store(nil)
		return
	}
	p.mediumOf.Store(&fn)
}

// medium is the peer's medium, nil while unknown.
func (p *Peer) medium() *Medium {
	fn := p.mediumOf.Load()
	if fn == nil {
		return nil
	}
	m := (*fn)()
	return &m
}

// SetSpecificationVersion sets the report of the SpecificationVersion the peer
// states in its BasicInformation, 0 while unknown. fn may be called with any
// lock of the caller held, so it takes none. nil removes it.
func (p *Peer) SetSpecificationVersion(fn func() uint32) {
	if fn == nil {
		p.statedVersion.Store(nil)
		return
	}
	p.statedVersion.Store(&fn)
}

// SpecificationVersion is the higher of the two the peer states, in its
// BasicInformation and in the parameters of its last session that had any; 0
// for a peer that states none. Either may be known before the other after the
// peer's firmware changed. Mirrors matter.js Peer.sessionParameters, its
// specificationVersion (packages/protocol/src/peer/Peer.ts:306-308 at
// 2fc8945be).
func (p *Peer) SpecificationVersion() uint32 {
	var stated uint32
	if fn := p.statedVersion.Load(); fn != nil {
		stated = (*fn)()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.desc.ReportedSessionParameters; r != nil {
		return max(stated, r.SpecificationVersion)
	}
	return stated
}

// Version is the profile of the Matter version the peer's data is described
// in, of its [Peer.SpecificationVersion] ([schema.VersionProfileNearest]).
// Every reader of the peer's data takes it from here.
func (p *Peer) Version() *schema.VersionProfile {
	return schema.VersionProfileNearest(p.SpecificationVersion())
}

// ForgetSpecificationVersion drops the version the peer stated in a session,
// on record too, and leaves its BasicInformation's. The holder of that calls it
// when the peer states a lower version there than before: an older firmware was
// put back, and what a former session stated is the replaced one's. The
// parameters of the next session count again.
func (p *Peer) ForgetSpecificationVersion() {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.desc.ReportedSessionParameters
	if r == nil || r.SpecificationVersion == 0 {
		return
	}
	kept := *r
	kept.SpecificationVersion = 0
	p.desc.ReportedSessionParameters = &kept
	p.changedLocked()
}

// PathLimits are the numbers of paths a peer says it takes in one request; 0
// is a number it does not state.
type PathLimits struct{ Read, Subscribe int }

// SetPathLimits sets the report of what the peer states in its
// BasicInformation's CapabilityMinima. nil removes it.
func (p *Peer) SetPathLimits(fn func() PathLimits) {
	if fn == nil {
		p.pathLimitsOf.Store(nil)
		return
	}
	p.pathLimitsOf.Store(&fn)
}

// PathLimits are the numbers of paths the peer states, 0 while unknown
// (packages/protocol/src/peer/Peer.ts:243-249 at 2fc8945be).
func (p *Peer) PathLimits() PathLimits {
	if fn := p.pathLimitsOf.Load(); fn != nil {
		return (*fn)()
	}
	return PathLimits{}
}

// Networks are the network profiles of the peer's set.
func (p *Peer) Networks() *NetworkProfiles { return p.set.networks }

// Network is the profile of the peer's medium — matter.js Peer.network
// (Peer.ts:336-338), NetworkProfiles.forPeer.
func (p *Peer) Network() *NetworkProfile { return p.set.networks.ForPeer(p) }

// LITMinIdleInterval is the idle interval assumed of a peer that operates as
// LIT ICD and never named its SII. With the usual default of 500 ms it would
// be sent the same message many times while it sleeps. The value is
// matter.js's (packages/protocol/src/peer/Peer.ts:59 at 2fc8945be).
const LITMinIdleInterval = 5 * time.Second

// SetLongIdleTimeOperating sets the report of the peer's physical property
// isLongIdleTimeOperating — a LIT ICD operating as LIT — which
// [Peer.SessionParameters] reads (Peer.ts:311-321). nil removes it.
func (p *Peer) SetLongIdleTimeOperating(fn func() bool) {
	if fn == nil {
		p.litOperating.Store(nil)
		return
	}
	p.litOperating.Store(&fn)
}

// SetICDAwait sets the report of whether the peer is a LIT ICD the controller
// awaits — its ICD wakefulness's RequiresAwait. While it reports true the
// address monitor never probes the peer (adoptICDAddress). nil removes it.
func (p *Peer) SetICDAwait(fn func() bool) {
	if fn == nil {
		p.icdAwait.Store(nil)
		return
	}
	p.icdAwait.Store(&fn)
}

func (p *Peer) icdAwaited() bool {
	fn := p.icdAwait.Load()
	return fn != nil && (*fn)()
}

// newPeer builds the peer d describes — Peer.ts:95-188. The peer's
// service is its node's operational instance on fabric's compressed
// fabric id (:108-117), reachable at once when an operational address is
// known (:119-122).
func newPeer(s *Set, d Descriptor, fabric handshake.Fabric) *Peer {
	ctx, cancel := context.WithCancel(context.Background())
	p := &Peer{
		set:     s,
		address: d.Address,
		service: s.ctx.Names.Service(fabric.Identity.CompressedFabricID, d.Address.NodeID),
		log:     s.log.With(slog.String("peer", addressString(d.Address))),
		ctx:     ctx,
		cancel:  cancel,
		desc:    d.clone(),
	}
	p.status = p.service.Status()
	if d.OperationalAddress != nil {
		p.status.SetReachable(true)
	}
	return p
}

// start begins observing the service: on a change the discovery data
// follows the TXT record and the address check is scheduled
// (Peer.ts:126-139).
func (p *Peer) start() {
	changes := p.service.Changes(p.ctx)
	p.goWork(func() {
		for range changes {
			p.onServiceChanged()
		}
	})
}

// goWork runs fn as one of the peer's workers (matter.js Peer.#workers),
// unless the peer is closed; it reports whether fn was started.
func (p *Peer) goWork(fn func()) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.workers.Add(1)
	go func() {
		defer p.workers.Done()
		fn()
	}()
	return true
}

// onServiceChanged: an operational TXT record states SII, SAI, SAT, T and
// ICD as a group, so one it omits no longer applies; the record's keys
// overlay the rest (Peer.ts:126-135). Then the address check is scheduled
// (:137-138). Ahead of matter.js, a peer with a session learns its proven
// host from the changed addresses (learnHostLocked).
func (p *Peer) onServiceChanged() {
	hasTXT := p.service.HasTXTRecord()
	parsed := p.service.TXTData()
	discovered := p.discovered()
	p.mu.Lock()
	merged := overlayTXT(cleared(p.desc.DiscoveryData, hasTXT), parsed)
	if p.desc.DiscoveryData == nil || !sameTXT(*p.desc.DiscoveryData, merged) {
		p.desc.DiscoveryData = &merged
		p.changedLocked()
	}
	p.learnHostLocked(discovered)
	p.mu.Unlock()
	p.scheduleAddressCheck()
	p.goWork(p.checkUnanswered)
}

// cleared copies dd with the operational keys dropped when a TXT record
// is present.
func cleared(dd *discovery.TXTData, hasTXT bool) discovery.TXTData {
	var out discovery.TXTData
	if dd != nil {
		out = *dd
	}
	if hasTXT {
		out.SII, out.SAI, out.SAT, out.T, out.ICD = nil, nil, nil, nil, nil
	}
	return out
}

// overlayTXT is the object spread {...base, ...over} over the keys over
// states.
func overlayTXT(base, over discovery.TXTData) discovery.TXTData {
	pick := func(dst **string, v *string) {
		if v != nil {
			*dst = v
		}
	}
	pick(&base.VP, over.VP)
	pick(&base.DN, over.DN)
	pick(&base.RI, over.RI)
	pick(&base.PI, over.PI)
	if over.DT != nil {
		base.DT = over.DT
	}
	if over.PH != nil {
		base.PH = over.PH
	}
	if over.SII != nil {
		base.SII = over.SII
	}
	if over.SAI != nil {
		base.SAI = over.SAI
	}
	if over.SAT != nil {
		base.SAT = over.SAT
	}
	if over.T != nil {
		base.T = over.T
	}
	if over.ICD != nil {
		base.ICD = over.ICD
	}
	return base
}

// sameTXT compares two discovery data sets by value (isDeepEqual,
// PeerDescriptor.ts:133-140).
func sameTXT(a, b discovery.TXTData) bool {
	return eqPtr(a.VP, b.VP) && eqPtr(a.DN, b.DN) && eqPtr(a.RI, b.RI) && eqPtr(a.PI, b.PI) &&
		eqPtr(a.DT, b.DT) && eqPtr(a.PH, b.PH) && eqPtr(a.SII, b.SII) && eqPtr(a.SAI, b.SAI) &&
		eqPtr(a.SAT, b.SAT) && eqPtr(a.T, b.T) && eqPtr(a.ICD, b.ICD)
}

func eqPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// mergeKnown applies AddKnownPeer's rules to a known peer
// (PeerSet.ts:315-337).
func (p *Peer) mergeKnown(d Descriptor) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d.OperationalAddress != nil && !sameUDPAddr(p.desc.OperationalAddress, d.OperationalAddress) {
		p.desc.OperationalAddress = cloneUDPAddr(d.OperationalAddress)
		p.changedLocked()
	}
	// The proven host is this module's (Descriptor.OperationalHost): a
	// known one is taken, an unknown one leaves the peer's as it was.
	if d.OperationalHost != "" && d.OperationalHost != p.desc.OperationalHost {
		p.desc.OperationalHost = d.OperationalHost
		p.changedLocked()
	}
	if d.DiscoveryData != nil {
		merged := *d.DiscoveryData
		if p.desc.DiscoveryData != nil {
			merged = overlayTXT(merged, *p.desc.DiscoveryData)
		}
		if p.desc.DiscoveryData == nil || !sameTXT(*p.desc.DiscoveryData, merged) {
			p.desc.DiscoveryData = &merged
			p.changedLocked()
		}
	}
	if p.desc.ReportedSessionParameters == nil && d.ReportedSessionParameters != nil {
		r := *d.ReportedSessionParameters
		p.desc.ReportedSessionParameters = &r
		p.changedLocked()
	}
	if !p.desc.TCPUnsupported && d.TCPUnsupported {
		p.desc.TCPUnsupported = true // PeerSet.ts:333-335
		p.changedLocked()
	}
}

// changedLocked records a descriptor change: one save runs for every
// burst of changes made before it takes its copy — matter.js's #isSaving
// guard (packages/protocol/src/peer/Peer.ts:99-106 at 2fc8945be: a change
// while #isSaving is set starts no save) around #save (:566-570: it clears
// #isSaving, then awaits #updated.emit). A change made after the copy is
// saved again by the same worker, not by a second one. This module's
// reasoning, not a matter.js statement: two goroutines could reach the
// store in either order and the older copy overwrite the newer
// (TestSaveKeepsTheNewestDescriptor).
func (p *Peer) changedLocked() {
	if p.closed {
		return
	}
	if p.saving {
		p.resave = true
		return
	}
	p.saving = true
	p.workers.Add(1)
	go func() {
		defer p.workers.Done()
		for p.save() {
		}
	}()
}

// save stores one copy of the descriptor and reports the update; a store
// error is logged at error level, as matter.js logs a failed worker
// (general/src/util/Multiplex.ts:41-47). It reports whether a change made
// after the copy asks for another save; otherwise the worker ends. The
// save is the peer's own work, detached from any caller, so it runs on
// [context.Background]; Close waits for it.
func (p *Peer) save() (again bool) {
	p.mu.Lock()
	p.resave = false
	d := p.desc.clone()
	p.mu.Unlock()
	if st := p.set.ctx.Store; st != nil {
		if err := st.SavePeer(context.Background(), d); err != nil {
			p.log.Error("matter.controller.peer.save_failed", slog.Any("err", err))
		}
	}
	p.events.updated.Emit(p.log, observerPanic, "updated", struct{}{})
	p.mu.Lock()
	defer p.mu.Unlock()
	again = p.resave
	p.saving = again
	return again
}

// addSession takes a session of the peer: the operational address follows
// the session's (UDP branch of Peer.ts:141-166), the session's reported
// parameters replace the descriptor's when it reported any (:176-178),
// and the session leaves the peer when it begins to close (:168-174).
//
// It never waits. Until the set announced the peer ([Set.OnPeerAdded]) the
// session's announcement — the session-added event and the watch for its
// close — is held and delivered once the peer-added observers returned
// ([Peer.announce]), so they see the peer before any session of it, also
// one an Adopt of the same address hands it meanwhile, from another
// goroutine or from a peer-added observer itself. matter.js orders the
// two by construction: PeerSet.added (packages/protocol/src/peer/PeerSet.ts:131-133
// at 2fc8945be) is emitted inside BasicSet.add (`#added`,
// packages/general/src/util/Set.ts:140), which runs before the adopting call
// adds its session (PeerSet.ts:121-124).
func (p *Peer) addSession(s *exchange.Session) {
	// The discovered addresses are read before the lock: the read takes
	// the discovery cache's lock, and no session read waits behind it.
	discovered := p.discovered()
	at := p.lockAt(s)
	if p.closed || slices.Contains(p.sessions, s) {
		p.mu.Unlock()
		return
	}
	p.sessions = append(p.sessions, s)
	p.busyUntil = time.Time{}
	p.followAddressLocked(s, at, discovered)
	// A later move of the session — a migration, or a new exchange the
	// node opened from another address — carries the operational address
	// with it: matter.js Peer.ts:161-163 observes
	// MessageChannel.networkAddressChanged, which the socket swap of
	// ExchangeManager.ts:478-480 at 2fc8945be emits.
	stopRoute := s.OnRouteChanged(func(route.Route) { p.followAddress(s) })
	stopRetrans := s.OnRetransmission(func() { p.goWork(p.checkUnanswered) })
	stopHeard := s.OnReceived(func() { p.events.heard.Emit(p.log, observerPanic, "heard", struct{}{}) })
	stopFollow := func() { stopRoute(); stopRetrans(); stopHeard() }
	// Only a known medium pads the session's exchanges: the unknown
	// fallback would inflate every exchange of a peer never characterised
	// (Peer.ts:183-186).
	s.SetPeerMargins(func() *exchange.Margins {
		if p.medium() == nil {
			return nil
		}
		m := p.Network().Margins
		return &m
	})
	if r := s.ReportedParameters(); r != nil && (p.desc.ReportedSessionParameters == nil || *p.desc.ReportedSessionParameters != *r) {
		p.desc.ReportedSessionParameters = r
		p.changedLocked()
	}
	// A session that reports a TCP server lifts the flag (Peer.ts:176-180).
	if r := s.ReportedParameters(); r != nil && p.desc.TCPUnsupported && exchange.PeerParameters(r).SupportedTransports&sessionparams.TransportTCPServer != 0 {
		p.desc.TCPUnsupported = false
		p.changedLocked()
	}
	if !p.announced {
		p.pendingAdded = append(p.pendingAdded, pendingSession{s: s, stopFollow: stopFollow})
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	p.sessionAnnounced(s, stopFollow)
}

// pendingSession is a session added before its peer was announced, with
// the end of what the peer observes of it.
type pendingSession struct {
	s          *exchange.Session
	stopFollow func()
}

// announce delivers the sessions added before the set announced the peer,
// in order, until none is left, and then marks the peer announced: a
// session added while it delivers is delivered too, and from the mark on
// addSession delivers its own. The set calls it once its peer-added
// observers returned.
func (p *Peer) announce() {
	for {
		p.mu.Lock()
		pending := p.pendingAdded
		p.pendingAdded = nil
		if len(pending) == 0 {
			p.announced = true
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()
		for _, a := range pending {
			p.sessionAnnounced(a.s, a.stopFollow)
		}
	}
}

// sessionAnnounced is the announcement of a session the peer took: the
// connection process yields to it, the session-added observers run, and
// the session leaves the peer when it begins to close.
func (p *Peer) sessionAnnounced(s *exchange.Session, stopFollow func()) {
	p.sessionAdded()
	p.events.sessionAdded.Emit(p.log, observerPanic, "session_added", s)
	// The worker ends the follow; a peer closed since the unlock starts
	// none, so the follow ends here.
	if !p.goWork(func() {
		defer stopFollow()
		select {
		case <-s.Closing():
			p.removeSession(s)
		case <-p.ctx.Done():
		}
	}) {
		stopFollow()
	}
}

// lockAt takes the peer's lock and returns the address s is at then
// ([located]), nil for a route without one. The address is located before
// the lock is taken, and again when the session moved meanwhile.
func (p *Peer) lockAt(s *exchange.Session) *net.UDPAddr {
	for {
		r := s.Route()
		at := located(r.UDPAddr())
		p.mu.Lock()
		if s.Route() == r {
			return at
		}
		p.mu.Unlock()
	}
}

// followAddressLocked makes the session's address the operational address
// (Peer.ts:142-144, :161-163).
//
// A TCP session's remote port may be ephemeral (an inbound connection):
// the operational address takes the discovered port (Peer.ts:149-160).
//
// With the address it learns the proven host, ahead of matter.js
// (learnHostLocked). matter.js follows the address only, at the same two
// sites (Peer.ts:142-144 and :161-163 at 2fc8945be).
//
// addrs are the service's discovered addresses, read by the caller before
// it took the lock (addSession).
//
// at is the session's address, from lockAt.
func (p *Peer) followAddressLocked(s *exchange.Session, at *net.UDPAddr, addrs []discovery.Address) {
	a := at
	if a == nil {
		return
	}
	if s.Transport() == route.TransportTCP {
		if len(addrs) == 0 {
			return
		}
		a = &net.UDPAddr{IP: a.IP, Port: int(addrs[0].Port), Zone: a.Zone}
	}
	if !sameUDPAddr(p.desc.OperationalAddress, a) {
		p.desc.OperationalAddress = cloneUDPAddr(a)
		p.changedLocked()
	}
	p.learnHostLocked(addrs)
}

// learnHostLocked learns the proven host, ahead of matter.js
// (BD-Matter-ProvenOperationalHost): while the peer has a session, the
// discovered SRV target that owns the operational address becomes the
// descriptor's OperationalHost; an address no discovered target owns
// leaves the host as it was. It runs when a session follows its address
// (followAddressLocked), when the service changes (onServiceChanged) and
// before addresses are ranked (shiftLocked, orderForPeer): a session made
// from the stored address at start precedes discovery, which names the
// target only later (issue 488).
func (p *Peer) learnHostLocked(discovered []discovery.Address) {
	if len(p.sessions) == 0 || p.desc.OperationalAddress == nil {
		return
	}
	if h := hostOwning(discovered, p.desc.OperationalAddress); h != "" && h != p.desc.OperationalHost {
		p.desc.OperationalHost = h
		p.changedLocked()
	}
}

// learnHost is learnHostLocked under the peer's lock.
func (p *Peer) learnHost(discovered []discovery.Address) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.learnHostLocked(discovered)
}

// followAddress makes the session's address, after a migration, the
// operational address (Peer.ts:161-163, MessageChannel.networkAddressChanged).
func (p *Peer) followAddress(s *exchange.Session) {
	discovered := p.discovered()
	at := p.lockAt(s)
	defer p.mu.Unlock()
	p.followAddressLocked(s, at, discovered)
}

// removeSession drops a closing session; the set's disconnected observers
// run when it was the last (PeerSet.ts:97-101), then the peer's
// session-deleted ones (the set observes the peer's sessions first).
func (p *Peer) removeSession(s *exchange.Session) {
	p.mu.Lock()
	n := len(p.sessions)
	p.sessions = slices.DeleteFunc(p.sessions, func(x *exchange.Session) bool { return x == s })
	removed := n > len(p.sessions)
	last := removed && len(p.sessions) == 0
	p.mu.Unlock()
	if last {
		p.set.events.disconnected.Emit(p.set.log, observerPanic, "disconnected", p)
	}
	if !removed {
		return
	}
	p.events.sessionDeleted.Emit(p.log, observerPanic, "session_deleted", s)
}

// Exchanges is the exchange manager the peer's sessions live on — the
// one of its set (matter.js PeerConnection.Context.exchanges, read by
// PeerExchangeProvider.ts:125-129).
func (p *Peer) Exchanges() *exchange.Manager { return p.set.ctx.Exchanges }

// Address is the peer's address.
func (p *Peer) Address() exchange.PeerAddress { return p.address }

// Descriptor returns a copy of the peer's descriptor.
func (p *Peer) Descriptor() Descriptor {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.desc.clone()
}

// operationalHost is the descriptor's OperationalHost.
func (p *Peer) operationalHost() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.desc.OperationalHost
}

// Sessions returns the peer's sessions.
func (p *Peer) Sessions() []*exchange.Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sessions)
}

// Service is the peer's operational DNS-SD service.
func (p *Peer) Service() *discovery.Service { return p.service }

// HasSession reports whether the peer has a session that is neither
// closing nor lost (Peer.ts:562-564).
func (p *Peer) HasSession() bool { return p.NewestSession() != nil }

// NewestSession is the live session the peer was last heard from on — the
// highest [exchange.Session.ActiveTimestamp], the first of equals — nil
// when none (Peer.ts:572-592).
//
// A session this node responds to joins the peer once its handshake
// established it, while the messages the initiator sends on it are served
// from the start: a handler of such a session — a resumed one's first
// request, sent with the initiator's Success — may run before the peer
// holds it, and find NewestSession nil or another session. matter.js has
// the same order: it processes messages on an establishing session and
// adopts it into the peer at its establishment
// (packages/protocol/src/session/NodeSession.ts:221-232,
// packages/protocol/src/session/SessionManager.ts:384-389,
// packages/protocol/src/peer/PeerSet.ts:104 at 2fc8945be).
func (p *Peer) NewestSession() *exchange.Session { return p.newestOn(nil) }

// NewestSessionOn is [Peer.NewestSession] among the sessions over t —
// Peer.newestSession(type) (Peer.ts:572-592 at 2fc8945be).
func (p *Peer) NewestSessionOn(t route.Transport) *exchange.Session { return p.newestOn(&t) }

// SessionFor is the newest session over the first transport
// [Peer.ResolveTransports] lists for required and preferred that has one,
// the newest of all without a list — Peer.connect's lookup
// (Peer.ts:429-438), which PeerExchangeProvider repeats for each exchange
// (PeerExchangeProvider.ts:102-113).
func (p *Peer) SessionFor(required, preferred *route.Transport) *exchange.Session {
	return p.sessionFor(p.ResolveTransports(required, preferred))
}

func (p *Peer) sessionFor(transports []route.Transport) *exchange.Session {
	if transports == nil {
		return p.NewestSession()
	}
	for _, t := range transports {
		if s := p.NewestSessionOn(t); s != nil {
			return s
		}
	}
	return nil
}

// liveSessionLocked reports whether the peer holds a live session over
// one of transports, any transport for nil. The caller holds p.mu.
func (p *Peer) liveSessionLocked(transports []route.Transport) bool {
	for _, s := range p.sessions {
		if s.IsClosing() {
			continue
		}
		if transports == nil || slices.Contains(transports, s.Transport()) {
			return true
		}
	}
	return false
}

func (p *Peer) newestOn(t *route.Transport) *exchange.Session {
	// The order is the monotonic reading of the last message heard
	// (exchange.Session.ActiveMonotonic), so a wall-clock step between
	// two sessions' traffic does not reverse it — matter.js keeps
	// activeTimestamp on Time.nowUs (Session.ts:142-152 at 2fc8945be).
	var found *exchange.Session
	var at time.Duration
	for _, s := range p.Sessions() {
		// A closing session — closed, lost, or wound down at counter
		// rollover until its exchanges end — is not chosen (Peer.ts:577-580
		// at 2fc8945be); the Closing watcher (addSession) removes it soon
		// after.
		if s.IsClosing() {
			continue
		}
		if t != nil && s.Transport() != *t {
			continue
		}
		if mono, ok := s.ActiveMonotonic(); found == nil || (ok && at < mono) {
			found, at = s, mono
		}
	}
	return found
}

// SessionParameters is the best guess of the peer's session parameters:
// what its last session reported, the intervals it does not report taken
// from its TXT record, [Peer.SpecificationVersion], the fallbacks for the
// rest. Mirrors matter.js Peer.sessionParameters (Peer.ts:287-323), of whose
// BasicInformation input it takes the SpecificationVersion alone; a peer marked
// TCP-unsupported has the TCP server role cleared. With no SII from either
// source, a LIT-operating peer's idle interval is [LITMinIdleInterval]
// (:311-321).
func (p *Peer) SessionParameters() sessionparams.Parameters {
	p.mu.Lock()
	var r sessionparams.Parameters
	if p.desc.ReportedSessionParameters != nil {
		r = *p.desc.ReportedSessionParameters
	}
	var dd discovery.TXTData
	if p.desc.DiscoveryData != nil {
		dd = *p.desc.DiscoveryData
	}
	unsupported := p.desc.TCPUnsupported
	p.mu.Unlock()
	r.SpecificationVersion = p.SpecificationVersion()
	if r.SessionIdleInterval == 0 && dd.SII != nil {
		r.SessionIdleInterval = uint32(dd.SII.Milliseconds()) //nolint:gosec // TXTData bounds SII to one hour
	}
	if fn := p.litOperating.Load(); fn != nil && r.SessionIdleInterval == 0 && (*fn)() {
		r.SessionIdleInterval = uint32(LITMinIdleInterval.Milliseconds()) //nolint:gosec // 5000 ms
	}
	if r.SessionActiveInterval == 0 && dd.SAI != nil {
		r.SessionActiveInterval = uint32(dd.SAI.Milliseconds()) //nolint:gosec // TXTData bounds SAI to one hour
	}
	if r.SessionActiveThreshold == 0 && dd.SAT != nil {
		r.SessionActiveThreshold = uint16(dd.SAT.Milliseconds()) //nolint:gosec // TXTData bounds SAT to 65535 ms
	}
	out := exchange.PeerParameters(&r)
	if unsupported {
		// A TCP-unsupported peer keeps its client role and loses the server
		// one (Peer.ts:296-299).
		out.SupportedTransports &^= sessionparams.TransportTCPServer
	}
	return out
}

// Disconnect aborts the connection process and waits for it to end; with
// a cause it also gives up every session with the peer, as one known
// unreachable (we removed our fabric from it, say), without the
// CloseSession of a graceful close. Without a cause the sessions stay.
// Mirrors matter.js Peer.disconnect (Peer.ts:495-518), whose
// initiateForceClose marks each session lost (NodeSession.ts:457-459 at
// 2fc8945be).
func (p *Peer) Disconnect(ctx context.Context, cause error) {
	p.stopConnecting(ctx)
	if cause != nil {
		p.set.ctx.Exchanges.HandlePeerLossBefore(p.address, cause, nil)
	}
}

// Close closes the peer without removing what is stored of it: it stops
// observing, aborts its work, waits for the address monitor's run, closes each of its sessions gracefully
// (CloseSession on the wire), waits for its workers, closes its service
// and leaves the set. Mirrors matter.js Peer.close (Peer.ts:534-556).
func (p *Peer) Close(ctx context.Context) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	mon := p.monitor
	p.mu.Unlock()
	p.cancel()
	if mon != nil {
		mon.close()
	}
	mgr := p.set.ctx.Exchanges
	for _, s := range mgr.SessionsFor(p.address) {
		mgr.CloseSession(ctx, s)
	}
	p.workers.Wait()
	// A CASE session an attempt established after the sweep above (its
	// handshake returned as the context ended) is owned by nobody — the
	// closed peer declined to adopt it — so the sweep runs again once the
	// workers are done. The second sweep is this module's own: matter.js
	// Peer.close calls initiateClose() on the peer's sessions once
	// (Peer.ts:547-549 at 2fc8945be) and then awaits `#workers` (:551).
	for _, s := range mgr.SessionsFor(p.address) {
		mgr.CloseSession(ctx, s)
	}
	p.service.Close()
	p.set.remove(p)
}

// Delete closes the peer and forgets it: its resumption record and its
// stored descriptor go. Mirrors matter.js Peer.delete (Peer.ts:520-532);
// the descriptor's removal is the node layer's there.
//
// The record and the descriptor go also when ctx is done: they run on
// ctx's values without its cancellation, as a forgotten peer must not
// stay resumable.
func (p *Peer) Delete(ctx context.Context) {
	p.log.InfoContext(ctx, "matter.controller.peer.removing")
	p.Close(ctx)
	forget := context.WithoutCancel(ctx)
	if r := p.set.ctx.Resumption; r != nil {
		if _, err := r.DeleteResumptionRecord(forget, p.address); err != nil {
			p.log.ErrorContext(ctx, "matter.controller.peer.resumption_delete_failed", slog.Any("err", err))
		}
	}
	if st := p.set.ctx.Store; st != nil {
		if err := st.DeletePeer(forget, p.address); err != nil {
			p.log.ErrorContext(ctx, "matter.controller.peer.delete_failed", slog.Any("err", err))
		}
	}
}

// sameUDPAddr reports whether a and b are the same address, nil equal to
// nil — matter.js compares an operational address deeply before it
// replaces it (PeerDescriptor.ts:120-127).
func sameUDPAddr(a, b *net.UDPAddr) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.IP.Equal(b.IP) && a.Port == b.Port && a.Zone == b.Zone
}

func cloneUDPAddr(a *net.UDPAddr) *net.UDPAddr {
	c := *a
	c.IP = slices.Clone(a.IP)
	return &c
}
