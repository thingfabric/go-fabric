// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/action/client/subscription/ClientSubscriptions.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to packages/protocol/src/action/client/subscription/PeerSubscription.ts (matter.js) — pin lifts are followed function by function.

package interaction

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/ordered"
	"thingfabric.dev/go-fabric/schema"
)

// SubscriptionsConfig configures [NewSubscriptions].
type SubscriptionsConfig struct {
	// Clock paces the subscriptions' timeouts; nil is the system clock.
	Clock clock.Clock
	// Logger receives the diagnostics; nil is slog.Default().
	Logger *slog.Logger
	// ReportStarted is called with the first message of a report on an
	// established subscription, before the rest of its chunks, and gets the
	// session of that message. The report that answers a SubscribeRequest is
	// none of these. A panic in it is logged and contained. ctx is the handler base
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

// Subscriptions is the controller's subscription registry. It holds the
// user-facing subscriptions, routes the inbound reports to the peer
// subscriptions by peer and subscription id, and ends a subscription whose
// peer fell silent. One serves a controller (one exchange manager). It is
// safe for concurrent use.
//
// It has the behaviour of matter.js's ClientSubscriptions
// (packages/protocol/src/action/client/subscription/ClientSubscriptions.ts:34-281
// at 2fc8945be): tables that are walked in the order the subscriptions were
// added. There one timer is armed for the earliest deadline of all; here each
// peer subscription has its own, so that on the system clock subscriptions whose
// timeouts are due together end in no fixed order and their Closed callbacks may
// overlap (notes/parity/by_design.md BD-Matter-SubscriptionTimeoutPerSubscription).
type Subscriptions struct {
	clock         clock.Clock
	log           *slog.Logger
	reportStarted func(ctx context.Context, s *exchange.Session)
	// maxReport is [SubscriptionsConfig].MaxReportBytesPerSession.
	maxReport int

	// mu guards the fields from active to drained. A subscription's own lock
	// is taken inside it.
	mu     sync.Mutex
	active ordered.Map[*Subscription, struct{}]
	// peers are the peer subscriptions by peer and subscription id: a report
	// goes to the one its session's peer address and its id name, whichever
	// session of the peer it arrived on. All PASE sessions have one address,
	// without a fabric, so a report on one of them reaches the subscription of
	// another with that id, and the same id granted on a second one ends the
	// first one's subscription. A peer
	// without one is not in it.
	peers    ordered.Map[exchange.PeerAddress, *ordered.Map[uint32, *Subscription]]
	blocked  bool
	inFlight int
	drained  chan struct{}

	// readingCtx ends with BlockNewActivity: the in-flight report reads
	// stop.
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
// lifecycle.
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
	for forPeer := range r.peers.Values() {
		for s := range forPeer.Values() {
			s.unwatchLocked()
		}
	}
}

// isBlocked reports whether new report processing is blocked.
func (r *Subscriptions) isBlocked() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.blocked
}

// BlockNewActivity blocks new report processing, ends the reads in flight
// and waits for them. A second call waits as well. It returns ctx's error
// when ctx ends first.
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

// addActive registers a user-facing subscription.
func (r *Subscriptions) addActive(s *Subscription) {
	r.mu.Lock()
	r.active.Set(s, struct{}{})
	r.mu.Unlock()
}

// addPeer registers a peer subscription by (peer, id) and starts its timeout.
//
// A subscription the peer granted an id another one of ours still holds
// displaces it, and the displaced one is closed — a sustained one then
// re-establishes. Ahead of matter.js, which replaces the entry silently
// (packages/protocol/src/action/client/subscription/ClientSubscriptions.ts:140
// at 2fc8945be) and so leaves the displaced one without a timeout,
// where neither a report nor a timeout reaches it; connectedhomeip arms a
// liveness timer per subscription, so one that loses its id to a newer one
// still ends (src/app/ReadClient.cpp:1026-1043 at 043d5633). It is closed at
// once rather than at its own timeout.
func (r *Subscriptions) addPeer(s *Subscription) {
	id := s.ID()
	r.mu.Lock()
	forPeer, ok := r.peers.Get(s.peer)
	if !ok {
		forPeer = &ordered.Map[uint32, *Subscription]{}
		r.peers.Set(s.peer, forPeer)
	}
	displaced, _ := forPeer.Get(id)
	forPeer.Set(id, s)
	r.watchLocked(s)
	r.mu.Unlock()
	if displaced != nil && displaced != s {
		displaced.log.Info("matter.controller.interaction.subscription_displaced",
			slog.Uint64("subscription_id", uint64(id)), slog.Int("fabric_index", int(s.peer.FabricIndex)),
			slog.Uint64("node_id", uint64(s.peer.NodeID)))
		displaced.Close()
	}
}

// getPeer returns the peer subscription with id, nil for none.
func (r *Subscriptions) getPeer(addr exchange.PeerAddress, id uint32) *Subscription {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, _ := r.forPeerLocked(addr).Get(id)
	return s
}

// forPeerLocked are the subscriptions of the peer addr, an empty map of its
// own for none. r.mu is held.
func (r *Subscriptions) forPeerLocked(addr exchange.PeerAddress) *ordered.Map[uint32, *Subscription] {
	if forPeer, ok := r.peers.Get(addr); ok {
		return forPeer
	}
	return &ordered.Map[uint32, *Subscription]{}
}

// CloseForPeer closes the peer subscriptions of addr, in the order they were
// added. The sustained ones then establish theirs anew, which is what the
// address monitor wants after it moved a session to another address (in
// matter.js packages/protocol/src/peer/PeerAddressMonitor.ts:243-246 at
// 2fc8945be).
func (r *Subscriptions) CloseForPeer(addr exchange.PeerAddress) {
	r.mu.Lock()
	subs := slices.Collect(r.forPeerLocked(addr).Values())
	r.mu.Unlock()
	for _, s := range subs {
		s.Close()
	}
}

// remove unregisters a subscription and ends its timeout.
func (r *Subscriptions) remove(s *Subscription) {
	id := s.ID()
	r.mu.Lock()
	defer r.mu.Unlock()
	forPeer := r.forPeerLocked(s.peer)
	if held, _ := forPeer.Get(id); held == s {
		forPeer.Delete(id)
		if forPeer.Len() == 0 {
			r.peers.Delete(s.peer)
		}
	}
	r.active.Delete(s)
	s.unwatchLocked()
}

// Active returns the user-facing subscriptions, in the order they were
// added.
func (r *Subscriptions) Active() []*Subscription {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.AppendSeq(make([]*Subscription, 0, r.active.Len()), r.active.Keys())
}

// Close terminates every subscription: new reads are blocked and the reads in
// flight waited for, so that nothing is processed after the subscriptions
// closed; then every user-facing subscription is closed and waited for. It
// returns ctx's error when ctx ends first.
func (r *Subscriptions) Close(ctx context.Context) error {
	if err := r.BlockNewActivity(ctx); err != nil {
		return err
	}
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

// Subscription is a subscription with a peer: a plain one is the Matter
// subscription the peer granted, a sustained one establishes another
// whenever its underlying one is lost ([SubscribeRequest.Sustain]).
type Subscription struct {
	reg *Subscriptions
	// by is the interaction that established the subscription and holds it
	// until it closes ([Interaction.register]); nil without one.
	by      *Interaction
	peer    exchange.PeerAddress
	request SubscribeRequest
	log     *slog.Logger

	// ctx ends the subscription's work: Close cancels it.
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	// The registry's mu guards the three: whether a report is being read, and
	// the timer that ends the subscription when the peer falls silent, nil
	// while none runs. watch counts the timers, so that one that has fired
	// and waited for the lock knows whether it is the current one.
	reading bool
	silence clock.Timer
	watch   uint64

	// mu guards the fields from id to reportsStarted.
	mu                  sync.Mutex
	id                  uint32
	maxInterval         uint16
	maxPeerResponseTime time.Duration
	isClosed            bool
	// compactPriming: the first report of the subscribe request is expected
	// to be small ([primesCompactly]), so replacing the subscription costs
	// little.
	compactPriming bool
	// reportsStarted counts the reports the peer began to send on the
	// subscription.
	reportsStarted int

	// sustained is the state of a sustained subscription, nil for a
	// plain one.
	sustained *sustainedState
}

// peerVersion is the Matter version of the interaction's peer; the oldest
// served one for a subscription without an interaction.
func (s *Subscription) peerVersion() *schema.VersionProfile {
	if s.by == nil {
		return schema.VersionProfileNearest(0)
	}
	return s.by.PeerVersion()
}

// NoSubscription is the id of a subscription the peer has not granted yet.
const NoSubscription = ^uint32(0)

// watchLocked starts the time a peer subscription may be silent from now on;
// none once the registry blocks new activity. r.mu is held.
func (r *Subscriptions) watchLocked(s *Subscription) {
	s.unwatchLocked()
	if r.blocked {
		return
	}
	watch := s.watch
	s.silence = r.clock.AfterFunc(s.timeout(), func() {
		r.mu.Lock()
		current := s.watch == watch
		r.mu.Unlock()
		if current {
			s.timedOut()
		}
	})
}

// unwatchLocked ends the subscription's timeout, also one whose timer has
// fired and waits for the registry's mu, which is held.
func (s *Subscription) unwatchLocked() {
	s.watch++
	if s.silence != nil {
		s.silence.Stop()
		s.silence = nil
	}
}

// startReading suspends the subscription's timeout while a report of it is
// read.
func (r *Subscriptions) startReading(s *Subscription) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s.reading = true
	s.unwatchLocked()
}

// endReading starts the timeout anew once the report has ended, whatever became
// of it; a subscription that has left the registry meanwhile has none.
func (r *Subscriptions) endReading(s *Subscription) {
	id := s.ID()
	r.mu.Lock()
	defer r.mu.Unlock()
	s.reading = false
	if held, _ := r.forPeerLocked(s.peer).Get(id); held == s {
		r.watchLocked(s)
	}
}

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
// subscription the underlying one's, one hour without one.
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

// timeout is how long the peer may be silent: the maximum interval it
// granted, and twice the time its answers may take.
func (s *Subscription) timeout() time.Duration {
	return time.Duration(s.maxInterval)*time.Second + 2*s.maxPeerResponseTime
}

// timedOut closes a subscription past its deadline.
func (s *Subscription) timedOut() {
	s.log.Info("matter.controller.interaction.subscription_timed_out",
		slog.Uint64("subscription_id", uint64(s.ID())), slog.Int("fabric_index", int(s.peer.FabricIndex)),
		slog.Uint64("node_id", uint64(s.peer.NodeID)), slog.Duration("timeout", s.timeout()))
	s.Close()
}

// nextReportNumber counts a report the peer began to send on the
// subscription. [Subscription.reportInterrupted] takes the number to tell
// whether a newer one has begun since.
func (s *Subscription) nextReportNumber() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reportsStarted++
	return s.reportsStarted
}

// reportInterrupted closes the subscription when report number n
// ([Subscription.nextReportNumber]), which broke off, took it along: its
// owner then replaces it before its timeout, and the peer's late chunks are
// refused. It is lost when the report's middle is missing — a chunk that
// never came, or an unacknowledged status to a chunk with more to follow. An
// unacknowledged status to the last chunk leaves only the peer in doubt; the
// subscription is then replaced where that is cheap, with a compact priming.
// A closed subscription, and one with a newer report under way, stay as they
// are. The table is matter.js's
// (packages/protocol/src/action/client/subscription/PeerSubscription.ts:68-126
// at 2fc8945be).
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
// subscription's loop ended. The peer is told nothing: it learns from the
// InvalidSubscription its next report gets. It is idempotent.
//
//nolint:contextcheck // the callbacks get the handler base, not a caller's ctx
func (s *Subscription) Close() {
	s.mu.Lock()
	if s.isClosed {
		s.mu.Unlock()
		return
	}
	s.isClosed = true
	s.mu.Unlock()
	s.cancel()
	s.reg.remove(s)
	if s.by != nil {
		s.by.forget(s)
	}
	finish := func() {
		if s.request.Closed != nil {
			s.request.Closed(s.reg.BaseContext())
		}
		close(s.done)
	}
	if s.sustained != nil {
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
	return &Subscription{reg: r, peer: peer, request: req, log: log, ctx: ctx, cancel: cancel, done: make(chan struct{}), id: NoSubscription}
}
