// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
)

// SubscriptionsConfig configures [NewSubscriptions].
type SubscriptionsConfig struct {
	// Clock paces the liveness timer; nil is the system clock.
	Clock clock.Clock
	// Logger receives the diagnostics; nil is slog.Default().
	Logger *slog.Logger
	// ReportStarted is called when a report the peer pushes starts
	// arriving on one of its subscriptions, with the session it arrived
	// over; a priming report does not call it, and a panic in it is
	// logged and contained — matter.js ClientSubscriptions.reportStarted
	// (ClientSubscriptions.ts:152-158). ctx is the handler base
	// (BaseContext without its cancellation), as for the callbacks of a
	// [SubscribeRequest].
	ReportStarted func(ctx context.Context, s *exchange.Session)
	// MaxReportBytesPerSession bounds the report chunks a session's
	// interactions hold while the rest of their chunks arrive, each charged
	// its payload and decoded elements ([DefaultMaxReportBytesPerSession],
	// [ErrReportTooLarge]) — the subscription reports the registry
	// reads, and the interactions bound to it whose own
	// [Config].MaxReportBytesPerSession is zero; zero or less is
	// [DefaultMaxReportBytesPerSession].
	MaxReportBytesPerSession int
	// BaseContext is the parent of the context every exchange a peer
	// opens on the registry runs under — the reports it reads and, with
	// a [Server] built over the registry, every request the server
	// serves; nil is context.Background(). Only its values count: the
	// registry derives its own context from context.WithoutCancel of it
	// and ends that itself at [Subscriptions.BlockNewActivity], so a
	// cancellation or a deadline it carries never ends the reading. A
	// role stamps the host's request-scoped values here (the
	// controller's [thingfabric.dev/go-fabric/controller.Config].HandlerContext).
	BaseContext context.Context
}

// Subscriptions is the controller's subscription registry: the
// user-facing subscriptions, the peer subscriptions by (peer,
// subscription id) the inbound reports are routed by, and the liveness
// timer. One serves a controller (one exchange manager). It is matter.js
// ClientSubscriptions (packages/protocol/src/action/client/subscription/ClientSubscriptions.ts:34-281
// at effbe2151). It is safe for concurrent use.
type Subscriptions struct {
	clock         clock.Clock
	log           *slog.Logger
	reportStarted func(ctx context.Context, s *exchange.Session)
	// maxReport is [SubscriptionsConfig].MaxReportBytesPerSession.
	maxReport int

	// mu guards active, blocked, drained, peers and timer.
	mu       sync.Mutex
	active   map[*Subscription]struct{}
	peers    map[exchange.PeerAddress]map[uint32]*Subscription
	timer    clock.Timer
	blocked  bool
	inFlight int
	drained  chan struct{}

	// readingCtx ends with BlockNewActivity: the in-flight report reads
	// stop (readingAbortSignal, :65-71).
	readingCtx    context.Context
	readingCancel context.CancelFunc
	// values is the handler base the callbacks of the registry's
	// subscriptions get: BaseContext without its cancellation.
	values context.Context
}

// NewSubscriptions returns an empty registry.
func NewSubscriptions(cfg SubscriptionsConfig) *Subscriptions {
	r := &Subscriptions{
		clock:         cfg.Clock,
		log:           cfg.Logger,
		reportStarted: cfg.ReportStarted,
		maxReport:     cfg.MaxReportBytesPerSession,
		active:        make(map[*Subscription]struct{}),
		peers:         make(map[exchange.PeerAddress]map[uint32]*Subscription),
	}
	if r.clock == nil {
		r.clock = clock.System{}
	}
	if r.log == nil {
		r.log = slog.Default()
	}
	if r.maxReport <= 0 {
		r.maxReport = DefaultMaxReportBytesPerSession
	}
	base := cfg.BaseContext
	if base == nil {
		base = context.Background()
	}
	r.values = context.WithoutCancel(base)
	r.readingCtx, r.readingCancel = context.WithCancel(r.values)
	return r
}

// BaseContext is the handler base: [SubscriptionsConfig].BaseContext
// without its cancellation, context.Background() on a nil registry. It is
// the context every callback of the registry's subscriptions gets
// ([SubscribeRequest].Updated and its siblings, ReportStarted), and the
// one a role hands its observers of incoming traffic and of its own
// lifecycle (concept v15 §D, decision A6).
func (r *Subscriptions) BaseContext() context.Context {
	if r == nil || r.values == nil {
		return context.Background()
	}
	return r.values
}

// MaxReportBytesPerSession is the bound on the report chunks a session's
// interactions hold that the registry carries
// ([SubscriptionsConfig].MaxReportBytesPerSession, the default when it
// was zero or less), so an interaction bound outside the registry takes
// it too.
func (r *Subscriptions) MaxReportBytesPerSession() int { return r.maxReport }

// blockLocked blocks new report processing and ends the reads in flight;
// r.mu is held.
func (r *Subscriptions) blockLocked() {
	if r.blocked {
		return
	}
	r.blocked = true
	r.readingCancel()
	if r.timer != nil {
		r.timer.Stop()
	}
}

// IsBlocked reports whether new report processing is blocked (:58-63).
func (r *Subscriptions) IsBlocked() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.blocked
}

// BlockNewActivity blocks new report processing, ends the reads in flight
// and waits for them — ClientSubscriptions.blockNewActivity (:73-95). A
// second call waits as well. It returns ctx's error when ctx ends first.
func (r *Subscriptions) BlockNewActivity(ctx context.Context) error {
	r.mu.Lock()
	r.blockLocked()
	var wait chan struct{}
	if r.inFlight > 0 {
		if r.drained == nil {
			r.drained = make(chan struct{})
		}
		wait = r.drained
	}
	r.mu.Unlock()
	if wait == nil {
		return nil
	}
	select {
	case <-wait:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// addActive registers a user-facing subscription (:125-130).
func (r *Subscriptions) addActive(s *Subscription) {
	r.mu.Lock()
	r.active[s] = struct{}{}
	r.mu.Unlock()
}

// AddPeer registers a peer subscription by (peer, id) and restarts the
// liveness timer (:132-143).
//
// A subscription the peer granted an id another one of ours still holds
// displaces it, and the displaced one is closed — a sustained one then
// re-establishes. Ahead of matter.js, which replaces the entry silently
// (ClientSubscriptions.ts:140 at effbe2151) and so leaves the displaced
// one outside the liveness timer, where neither a report nor a timeout
// reaches it; connectedhomeip arms a liveness timer per subscription, so
// one that loses its id to a newer one still ends
// (src/app/ReadClient.cpp:1026-1043 at 043d5633). It is closed at once
// rather than at its own timeout (review II, R2-P6-fsm-2105).
func (r *Subscriptions) AddPeer(s *Subscription) {
	r.mu.Lock()
	forPeer := r.peers[s.peer]
	if forPeer == nil {
		forPeer = make(map[uint32]*Subscription)
		r.peers[s.peer] = forPeer
	}
	displaced := forPeer[s.ID()]
	forPeer[s.ID()] = s
	r.mu.Unlock()
	if displaced != nil && displaced != s {
		displaced.log.Info("matter.controller.interaction.subscription_displaced",
			slog.Uint64("subscription_id", uint64(s.ID())), slog.Int("fabric_index", int(s.peer.FabricIndex)),
			slog.Uint64("node_id", uint64(s.peer.NodeID)))
		displaced.Close()
	}
	r.ResetTimer()
}

// GetPeer returns the peer subscription with id, nil for none (:145-150).
func (r *Subscriptions) GetPeer(addr exchange.PeerAddress, id uint32) *Subscription {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peers[addr][id]
}

// CloseForPeer closes the peer subscriptions of addr, so they are
// re-established — after a session migrated to a new address
// (PeerAddressMonitor.ts:243-246 at effbe2151), as
// ClientSubscriptions.closeForPeer does (ClientSubscriptions.ts:163-171).
func (r *Subscriptions) CloseForPeer(addr exchange.PeerAddress) {
	r.mu.Lock()
	subs := make([]*Subscription, 0, len(r.peers[addr]))
	for _, s := range r.peers[addr] {
		subs = append(subs, s)
	}
	r.mu.Unlock()
	if len(subs) == 0 {
		return
	}
	for _, s := range subs {
		s.Close()
	}
	r.ResetTimer()
}

// Delete unregisters a subscription; the liveness timer stops once no
// peer subscription remains. Mirrors matter.js ClientSubscriptions.delete
// (ClientSubscriptions.ts:173-187 at effbe2151, the stop :184-186).
func (r *Subscriptions) Delete(s *Subscription) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if forPeer := r.peers[s.peer]; forPeer != nil && forPeer[s.ID()] == s {
		delete(forPeer, s.ID())
		if len(forPeer) == 0 {
			delete(r.peers, s.peer)
		}
	}
	delete(r.active, s)
	if len(r.peers) == 0 && r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

// Active returns the user-facing subscriptions (the iterator of :186-191).
func (r *Subscriptions) Active() []*Subscription {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*Subscription, 0, len(r.active))
	for s := range r.active {
		out = append(out, s)
	}
	return out
}

// Close terminates every subscription: new reads are blocked and the
// reads in flight drained, the timer stopped, every user-facing
// subscription closed and waited for — ClientSubscriptions.close
// (:193-219). It returns ctx's error when ctx ends first.
func (r *Subscriptions) Close(ctx context.Context) error {
	if err := r.BlockNewActivity(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.mu.Unlock()
	active := r.Active()
	for _, s := range active {
		s.Close()
	}
	for _, s := range active {
		select {
		case <-s.Done():
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// ResetTimer restarts the liveness timer for the peer subscriptions —
// ClientSubscriptions.resetTimer (:221-277): a subscription that is
// reading is skipped; one without a deadline gets now + its timeout; one
// past its deadline times out and closes; the timer is armed for the
// earliest deadline, or stopped when there is none or the registry is
// blocked.
func (r *Subscriptions) ResetTimer() {
	r.mu.Lock()
	if r.blocked {
		if r.timer != nil {
			r.timer.Stop()
		}
		r.mu.Unlock()
		return
	}
	now := r.clock.Now()
	var next time.Time
	var expired []*Subscription
	for _, forPeer := range r.peers {
		for _, s := range forPeer {
			s.mu.Lock()
			if s.isReading {
				s.mu.Unlock()
				continue
			}
			if s.timeoutAt.IsZero() {
				s.timeoutAt = now.Add(s.timeout())
			} else if !s.timeoutAt.After(now) {
				s.mu.Unlock()
				expired = append(expired, s)
				continue
			}
			at := s.timeoutAt
			s.mu.Unlock()
			if next.IsZero() || at.Before(next) {
				next = at
			}
		}
	}
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	if !next.IsZero() {
		r.timer = r.clock.AfterFunc(next.Sub(now), r.ResetTimer)
	}
	r.mu.Unlock()
	for _, s := range expired {
		s.timedOut()
	}
}

// Subscription is a subscription with a peer. A plain one is the Matter
// subscription the peer granted — matter.js PeerSubscription
// (PeerSubscription.ts:15-54) over ClientSubscription
// (ClientSubscription.ts:19-101); a sustained one keeps re-establishing
// its underlying subscription ([SubscribeRequest.Sustain]).
type Subscription struct {
	reg     *Subscriptions
	peer    exchange.PeerAddress
	request SubscribeRequest
	log     *slog.Logger

	// ctx is the subscription's abort (ClientSubscription.ts:41-44): Close
	// cancels it.
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	// closed is the registry's callback (CI:1058, :1101).
	closed func()

	// mu guards isClosed.
	mu                  sync.Mutex
	id                  uint32
	maxInterval         uint16
	maxPeerResponseTime time.Duration
	isReading           bool
	timeoutAt           time.Time
	isClosed            bool
	// compactPriming is PeerSubscription's #compactPriming
	// (PeerSubscription.ts:20, :30, :40 at effbe2151): the subscribe
	// request is estimated to prime with little data ([primesCompactly]),
	// standing in for the request that would replace the subscription.
	compactPriming bool
	// reportsStarted is #reportsStarted (:21): the reports the peer
	// started sending on the subscription.
	reportsStarted int

	// sustained is the state of a sustained subscription, nil for a
	// plain one.
	sustained *sustainedState
}

// NoSubscription is the id of a subscription the peer has not granted
// yet — ClientSubscription.NO_SUBSCRIPTION (ClientSubscription.ts:34,
// :104).
const NoSubscription = ^uint32(0)

// ID is the subscription id; [NoSubscription] for a sustained subscription
// between underlying ones.
func (s *Subscription) ID() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id
}

// Peer is the peer's address.
func (s *Subscription) Peer() exchange.PeerAddress { return s.peer }

// MaxInterval is the maximum interval the peer granted; for a sustained
// subscription the underlying one's, one hour without one
// (SustainedSubscription.ts:426-428).
func (s *Subscription) MaxInterval() time.Duration {
	if s.sustained != nil {
		if inner := s.sustained.current(); inner != nil {
			return inner.MaxInterval()
		}
		return time.Hour
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Duration(s.maxInterval) * time.Second
}

// Done is closed once the subscription closed and its Closed callback ran.
func (s *Subscription) Done() <-chan struct{} { return s.done }

// timeout is the liveness timeout: the maximum interval plus twice the
// maximum peer response time (PeerSubscription.ts:43-45).
func (s *Subscription) timeout() time.Duration {
	return time.Duration(s.maxInterval)*time.Second + 2*s.maxPeerResponseTime
}

// timedOut closes a subscription past its deadline (PeerSubscription.ts:47-58).
func (s *Subscription) timedOut() {
	s.log.Info("matter.controller.interaction.subscription_timed_out",
		slog.Uint64("subscription_id", uint64(s.ID())), slog.Int("fabric_index", int(s.peer.FabricIndex)),
		slog.Uint64("node_id", uint64(s.peer.NodeID)), slog.Duration("timeout", s.timeout()))
	s.Close()
}

// nextReportNumber counts a report the peer started sending on the
// subscription and returns the number to pass to
// [Subscription.reportInterrupted] for it. Mirrors matter.js
// PeerSubscription.nextReportNumber (PeerSubscription.ts:60-66 at
// effbe2151).
func (s *Subscription) nextReportNumber() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reportsStarted++
	return s.reportsStarted
}

// reportInterrupted decides whether the subscription is lost because
// report number n ([Subscription.nextReportNumber]) did not complete, and
// closes it if so — so its owner replaces it before its timeout, as a
// sustained subscription does, and the peer's late chunks are refused. An
// unacknowledged status to a chunk with more to follow closes it, as does
// a continuation chunk the peer never sent, whatever the priming; an
// unacknowledged status to a final report closes it only when its priming
// is compact; a subscription that is closed, or on which a newer report
// started, is kept as it is. The loss of a missing chunk logs its own line
// (subscription_lost_report_chunk_missing). Mirrors matter.js
// PeerSubscription.reportInterrupted (PeerSubscription.ts:68-126 at
// effbe2151, the table :80-87, the log :115-123).
func (s *Subscription) reportInterrupted(n int, interruption reportInterruption) {
	s.mu.Lock()
	ignore := s.isClosed || n != s.reportsStarted
	keep := interruption == reportFinalUnacknowledged && !s.compactPriming
	id := s.id
	s.mu.Unlock()
	attrs := []any{
		slog.Uint64("subscription_id", uint64(id)), slog.Int("fabric_index", int(s.peer.FabricIndex)),
		slog.Uint64("node_id", uint64(s.peer.NodeID)), slog.String("interruption", string(interruption)),
	}
	switch {
	case ignore:
		s.log.Debug("matter.controller.interaction.report_interrupted_ignored", attrs...)
	case keep:
		s.log.Debug("matter.controller.interaction.report_interrupted_kept", attrs...)
	case interruption == reportChunkMissing:
		s.log.Info("matter.controller.interaction.subscription_lost_report_chunk_missing", attrs...)
		s.Close()
	default:
		s.log.Info("matter.controller.interaction.subscription_lost_report_status_unacknowledged", attrs...)
		s.Close()
	}
}

// isClosedNow reports whether Close has run.
func (s *Subscription) isClosedNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.isClosed
}

// Close closes the subscription: its work is aborted, it leaves the
// registry and the request's Closed callback runs — after a sustained
// subscription's loop ended. The peer is told nothing
// (ClientRequest.ts:60-61): it learns from the InvalidSubscription its
// next report gets. Mirrors ClientSubscription.close
// (ClientSubscription.ts:65-97). It is idempotent.
//
//nolint:contextcheck // the callbacks get the handler base, not a caller's ctx (concept v15 §D, A6)
func (s *Subscription) Close() {
	s.mu.Lock()
	if s.isClosed {
		s.mu.Unlock()
		return
	}
	s.isClosed = true
	s.mu.Unlock()
	s.cancel()
	if s.closed != nil {
		s.closed()
	}
	finish := func() {
		if s.request.Closed != nil {
			s.request.Closed(s.reg.BaseContext())
		}
		close(s.done)
	}
	if s.sustained != nil {
		// A sustained subscription's worker ends first (:81-87).
		go func() {
			<-s.sustained.finished
			finish()
		}()
		return
	}
	finish()
}

// newSubscription builds a subscription of the registry.
func (r *Subscriptions) newSubscription(peer exchange.PeerAddress, req SubscribeRequest, log *slog.Logger) *Subscription {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Subscription{reg: r, peer: peer, request: req, log: log, ctx: ctx, cancel: cancel, done: make(chan struct{}), id: NoSubscription}
	s.closed = func() { r.Delete(s) }
	return s
}
