// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/action/client/subscription/SustainedSubscription.ts (matter.js) — pin lifts are followed function by function.

package interaction

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	clientpeer "thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/interactionseam"
	"thingfabric.dev/go-fabric/transport/route"
)

// defaultSustainRetries is the schedule a sustained subscription whose
// [SustainOptions].Retries is the zero value retries on, and the one a
// set Retries is merged over field by field: 15 s, doubling,
// at most an hour, a quarter of jitter, no timeout.
//
// Mirrors matter.js
// packages/protocol/src/action/client/subscription/SustainedSubscription.ts:614-630
// (SustainedSubscription.DefaultRetrySchedule) at 2fc8945be.
var defaultSustainRetries = clock.RetrySchedule{
	InitialInterval: 15 * time.Second,
	BackoffFactor:   2,
	MaximumInterval: time.Hour,
	JitterFactor:    0.25,
}

// NoMaximumInterval is the MaximumInterval of a [SustainOptions].Retries
// that leaves the schedule without a maximum interval, where a zero field
// takes the default schedule's hour. Any negative MaximumInterval means the same.
const NoMaximumInterval time.Duration = -1

// NoJitter is the JitterFactor of a [SustainOptions].Retries that leaves
// the schedule without jitter, where a zero field takes the default
// schedule's quarter. Any negative JitterFactor means the same.
const NoJitter float64 = -1

// sustainRetries is the schedule a sustained subscription retries on: the
// Retries asked for, merged field by field over defaultSustainRetries, a zero
// field taking the default's, without a timeout or count: a sustained
// subscription is retried until it is closed — matter.js
// "RetrySchedule.Configuration(SustainedSubscription.DefaultRetrySchedule,
// sustainRetries)" (packages/protocol/src/action/client/ClientInteraction.ts:267-270),
// "{ ...defaults, ...config }" (packages/general/src/net/RetrySchedule.ts:114-119)
// at 2fc8945be. matter.js sets that configuration per ClientInteraction
// (ClientInteraction.ts:178, :1177), this module per request.
func sustainRetries(asked clock.RetrySchedule) clock.RetrySchedule {
	s := asked.WithDefaults(defaultSustainRetries)
	s.Timeout, s.MaximumCount = 0, 0
	return s
}

// sustainedState is what a sustained subscription keeps beside its
// Subscription.
type sustainedState struct {
	// opts are the request's Sustain; the Subscription's own request is
	// without it, as every attempt's is. node is what a client node takes part
	// with, zero for any other caller.
	opts     SustainOptions
	node     interactionseam.SustainNode
	log      *slog.Logger
	finished chan struct{}

	// mu guards what follows.
	mu     sync.Mutex
	inner  *Subscription
	active bool
	// maxEvent is the highest event number delivered, valid once hasEvent.
	maxEvent datatype.EventNumber
	hasEvent bool
	// failureLogged: the one warning of logLocalFailure is out.
	failureLogged bool
}

// MaxEventNumber is the highest event number of the reports a sustained
// subscription delivered to its Updated callback, false before the first
// event; it never decreases. A plain subscription reports none. Mirrors
// matter.js SustainedSubscription.maxEventNumber
// (packages/protocol/src/action/client/subscription/SustainedSubscription.ts:105-114)
// at 2fc8945be.
func (s *Subscription) MaxEventNumber() (datatype.EventNumber, bool) {
	if s.sustained == nil {
		return 0, false
	}
	s.sustained.mu.Lock()
	defer s.sustained.mu.Unlock()
	return s.sustained.maxEvent, s.sustained.hasEvent
}

// deliver hands r to the consumer and counts its events once the consumer
// returned. Mirrors matter.js SustainedSubscription.#deliver and
// #raiseMaxEventNumber
// (packages/protocol/src/action/client/subscription/SustainedSubscription.ts:339-364)
// at 2fc8945be, the maxEventNumberChanged hook included: a failure of the
// consumer is the subscriber's own, logged by #logLocalFailure's rule
// (:344-348), and the report's events still count (:349-351).
func (st *sustainedState) deliver(ctx context.Context, r *Report, consumer func(context.Context, *Report) error) error {
	if err := consumer(ctx, r); err != nil {
		st.logLocalFailure("processing a report", err)
	}
	st.mu.Lock()
	raised := false
	for i := range r.Events {
		if n := r.Events[i].Number; !st.hasEvent || n > st.maxEvent {
			st.maxEvent, st.hasEvent, raised = n, true, true
		}
	}
	number := st.maxEvent
	st.mu.Unlock()
	if !raised || st.opts.MaxEventNumberChanged == nil {
		return nil
	}
	if err := st.opts.MaxEventNumberChanged(ctx, number); err != nil {
		st.logLocalFailure("telling the highest event number", err)
	}
	return nil
}

// logLocalFailure logs a failure of the subscription's own processing: the
// first as a warning, later ones at debug, since a peer can trigger one with
// every report. Mirrors matter.js SustainedSubscription.#logLocalFailure
// (packages/protocol/src/action/client/subscription/SustainedSubscription.ts:366-377)
// at 2fc8945be.
func (st *sustainedState) logLocalFailure(what string, err error) {
	if st.log == nil {
		return
	}
	st.mu.Lock()
	first := !st.failureLogged
	st.failureLogged = true
	st.mu.Unlock()
	logf := st.log.Debug
	if first {
		logf = st.log.Warn
	}
	logf("matter.controller.interaction.sustain_local_failure", slog.String("what", what), slog.Any("err", err))
}

// delivering is the consumer reached through deliver, nil without one
// (SustainedSubscription.ts:120-121 at 2fc8945be).
func (st *sustainedState) delivering(consumer func(context.Context, *Report) error) func(context.Context, *Report) error {
	if consumer == nil {
		return nil
	}
	return func(ctx context.Context, r *Report) error { return st.deliver(ctx, r, consumer) }
}

// requestNewEvents asks for the events above the highest one delivered,
// the request's filters kept until then. Mirrors matter.js
// SustainedSubscription.#requestNewEvents
// (packages/protocol/src/action/client/subscription/SustainedSubscription.ts:379-384)
// at 2fc8945be. After an event numbered 2^64-1 the bound is held at
// 2^64-1 rather than wrapping to 0, which would ask the peer for every
// event it still holds again: this module's own choice, as the
// controller's nextEventMin.
func (st *sustainedState) requestNewEvents(req SubscribeRequest) SubscribeRequest {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.hasEvent {
		next := st.maxEvent
		if next != math.MaxUint64 {
			next++
		}
		req.EventFilters = []im.EventMinimumNumber{{EventMin: next}}
	}
	return req
}

func (st *sustainedState) current() *Subscription {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.inner
}

// Active reports whether a sustained subscription holds an established
// underlying subscription — SustainedSubscription.active
// (SustainedSubscription.ts:91-96); a plain subscription is active until
// closed.
func (s *Subscription) Active() bool {
	if s.sustained == nil {
		select {
		case <-s.done:
			return false
		default:
			return true
		}
	}
	s.sustained.mu.Lock()
	defer s.sustained.mu.Unlock()
	return s.sustained.active
}

// sustain starts a sustained subscription — ClientInteraction.ts:1160-1186 at
// 2fc8945be with SustainedSubscription: the subscription is returned at once
// and its loop ([sustainRun]) establishes the underlying one,
// with a connection that does not time out (ClientInteraction.ts:1161-1163).
func (c *Interaction) sustain(peer exchange.PeerAddress, req SubscribeRequest, node interactionseam.SustainNode) (*Subscription, error) {
	opts := *req.Sustain
	req.Sustain = nil
	outer := c.subs.newSubscription(peer, req, c.log)
	outer.sustained = &sustainedState{opts: opts, node: node, finished: make(chan struct{}), log: c.log}
	err := c.register(outer, c.subs.addActive)
	go c.newSustainRun(outer).run(outer.ctx)
	if err != nil {
		// Closed meanwhile: register closed it, its loop ends at once.
		return nil, err
	}
	return outer, nil
}

// setActive is the active/inactive observable pair
// (SustainedSubscription.ts:403-447 at 2fc8945be).
//
//nolint:contextcheck // the callbacks get the handler base, not a caller's ctx
func (s *Subscription) setActive(active bool) {
	st := s.sustained
	st.mu.Lock()
	changed := st.active != active
	st.active = active
	st.mu.Unlock()
	// Every new underlying subscription is told to the host, also the one
	// made after a mode flip, through which the subscription stayed active;
	// the end of one only when it was active. Mirrors matter.js
	// SustainedSubscription.ts:403-447 (#setLive) at 2fc8945be.
	if (active || changed) && st.opts.ActiveChanged != nil {
		st.opts.ActiveChanged(s.reg.BaseContext(), active)
	}
}

// SITRetryInterval is the delay before a sustained subscription retries a
// peer whose subscribe failed while it required awaiting and that stopped
// requiring it since — a runtime LIT→SIT flip leaves no wake edge to park
// for (SIT_RETRY_INTERVAL, SustainedSubscription.ts:539-551 at 2fc8945be).
const SITRetryInterval = 15 * time.Second

// sustainRun keeps a sustained subscription established until its context
// ends: matter.js SustainedSubscription.#run (SustainedSubscription.ts:116-337
// at 2fc8945be). It is a state machine on one goroutine. Each state does its
// part and returns the next; what only the next one needs goes along as its
// argument, and the fields hold what outlives them.
//
//	starting                       attempting
//	attempting                     live, or failed
//	failed                         refreshing, after a pause or not, or parked
//	live                           replacing after a loss, or recreating
//	replacing, recreating, parked  refreshing
//	refreshing                     attempting
type sustainRun struct {
	c   *Interaction
	sub *Subscription
	st  *sustainedState
	// updated is the consumer reached through the count of the events.
	updated func(context.Context, *Report) error
	// bootstrap is the read before the first subscription, nil once it
	// succeeded.
	bootstrap func(context.Context) error
	// losses paces consecutive short-lived subscriptions, a schedule beside
	// that of the attempts, which starts over with every start as matter.js's
	// does (SustainedSubscription.ts:203 inside the loop of :139 at 2fc8945be;
	// connectedhomeip resets its count at every SubscribeResponse,
	// src/app/ReadClient.cpp:1189 at 043d5633). A subscription lost before it
	// lasted losses' current interval waits the next step before the
	// re-subscribe, one that lasted it starts losses over. "Short-lived" is
	// measured against the current interval, not the first step: after several
	// quick drops (the interval at, say, 16 min) a subscription that lasted 10
	// min and is then lost still waits 16 min and doubles the interval again.
	// So a peer that grants and drops at once is not re-subscribed without a
	// pause, and the failed attempts of an outage do not count against the
	// subscription that ends it. Ahead of matter.js; the rule is this
	// module's.
	losses *clock.RetryIntervals
	// releaseHold ends the live subscription's hold on the peer's
	// wakefulness, nil without one.
	releaseHold func()
}

// sustainPhase is a state of a [sustainRun]: it returns the next one.
type sustainPhase func(context.Context) sustainPhase

func (c *Interaction) newSustainRun(sub *Subscription) *sustainRun {
	r := &sustainRun{c: c, sub: sub, st: sub.sustained}
	r.updated = r.st.delivering(sub.request.Updated)
	r.bootstrap = r.st.node.BootstrapRead
	r.losses = r.newRetries()
	return r
}

// run goes from state to state. No state is entered once ctx ended, so none
// has to say whether its waits were cut short.
func (r *sustainRun) run(ctx context.Context) {
	defer func() {
		if inner := r.forget(); inner != nil {
			inner.Close()
		}
		r.sub.setActive(false)
		r.endHold()
		close(r.st.finished)
	}()
	for state := sustainPhase(r.starting); ctx.Err() == nil; {
		state = state(ctx)
	}
}

// starting is the first state. The peer is not probed: its session is trusted
// until a subscription on it is lost.
func (r *sustainRun) starting(ctx context.Context) sustainPhase {
	w := r.sub.wakefulness()
	req := r.request(w)
	r.awaitAwake(ctx, w)
	return r.attempting(req, r.newRetries())
}

// replacing follows a loss. The session may be gone with the subscription, so
// the peer is probed, unless it must be awaited: then its wake is the sign.
func (r *sustainRun) replacing(ctx context.Context) sustainPhase {
	w := r.sub.wakefulness()
	req := r.request(w)
	if requiresAwait(w) {
		r.awaitAwake(ctx, w)
	} else {
		r.probe(ctx)
	}
	return r.refreshing(req, r.newRetries())
}

// recreating follows a change of the peer's operating mode, with the old
// subscription torn down by us and the session untouched. The new one has to
// reach the peer while it is still active, so it goes out on the priority
// network whatever the caller pinned, and the subscription stays active unless
// the peer sleeps already (SustainedSubscription.ts:300-316).
func (r *sustainRun) recreating(ctx context.Context) sustainPhase {
	w := r.sub.wakefulness()
	req := r.request(w)
	req.Network = priorityNetwork
	r.awaitAwake(ctx, w)
	return r.refreshing(req, r.newRetries())
}

// parked follows a failed attempt on a peer that must be awaited. It has
// probably gone back to sleep, so its next wake counts and not the one it may
// still be in; the wait for it has a bound (awaitWake). One that need not be awaited any more has no wake to wait for
// and gets [SITRetryInterval], whenever it changed since the attempt. That is
// this module's choice: matter.js has the delay for a change between its own
// two reads only (SustainedSubscription.ts:163, :540;
// BD-Matter-SustainedSubscription-AwaitEndsAfterFailure).
func (r *sustainRun) parked(ctx context.Context) sustainPhase {
	w := r.sub.wakefulness()
	req := r.request(w)
	if requiresAwait(w) {
		_, next := w.AwakeSignal()
		r.awaitWake(ctx, w, next)
	} else {
		r.c.sleep(ctx, SITRetryInterval)
	}
	return r.refreshing(req, r.newRetries())
}

// refreshing brings a request up to date that follows another one, after the
// wait between the two: the host may have changed it, and events have come.
func (r *sustainRun) refreshing(req SubscribeRequest, retries *clock.RetryIntervals) sustainPhase {
	return func(context.Context) sustainPhase {
		return r.attempting(r.refresh(req), retries)
	}
}

// attempting is one attempt: the bootstrap read while it has not succeeded,
// then the subscribe. The connection both run on is waited for without a limit,
// the read's as well: a peer that was away when the run started is connected to
// when it returns, however long that took (matter.js gives the read the options
// of the subscribe, readSession in
// packages/protocol/src/action/client/ClientInteraction.ts:1148-1163
// at 2fc8945be).
func (r *sustainRun) attempting(req SubscribeRequest, retries *clock.RetryIntervals) sustainPhase {
	return func(ctx context.Context) sustainPhase {
		began := r.c.provider.Session()
		if r.bootstrap != nil {
			err := r.c.provider.Connect(ctx, unlimited(req.exchangeOptions()))
			if err == nil {
				err = r.bootstrap(ctx)
			}
			if err != nil {
				return r.failed(req, retries, began, err)
			}
			r.bootstrap = nil
			req = r.refresh(req)
		}
		closed, err := r.subscribe(ctx, req)
		if err != nil {
			return r.failed(req, retries, began, err)
		}
		return r.live(closed)
	}
}

// failed follows an attempt that established nothing. began is the session it
// started on, nil for none.
//
// An attempt on a peer that must be awaited may have failed only because that
// session was dead, as it is for the peer after a restart. Then the next attempt
// follows at once: it has no session, so it connects, and that wait ends when
// the peer is there. It happens once, for the next attempt starts on none.
func (r *sustainRun) failed(req SubscribeRequest, retries *clock.RetryIntervals, began *exchange.Session, err error) sustainPhase {
	return func(ctx context.Context) sustainPhase {
		r.sub.setActive(false)
		if requiresAwait(r.sub.wakefulness()) {
			if began != nil && r.c.provider.Session() == nil {
				r.c.log.InfoContext(ctx, "matter.controller.interaction.sustain_session_lost", r.nodeID(), slog.Any("err", err))
				return r.refreshing(req, retries)
			}
			r.c.log.InfoContext(ctx, "matter.controller.interaction.sustain_park", r.nodeID(), slog.Any("err", err))
			return r.parked
		}
		r.pauseUntilSession(ctx, retries, slog.Any("err", err))
		return r.refreshing(req, retries)
	}
}

// live is an established subscription, whose closed gets a value when it
// closes. It ends by a loss or by a change of the peer's operating mode.
func (r *sustainRun) live(closed <-chan struct{}) sustainPhase {
	return func(ctx context.Context) sustainPhase {
		// One read of the wakefulness decides what is held and what is watched,
		// from before the host is told: a registration that lands after it is
		// seen by awaitEnd, and the subscription recreated for it takes the hold.
		var modeChange <-chan struct{}
		if w := r.sub.wakefulness(); w != nil {
			modeChange = w.ModeSignal()
			r.releaseHold = w.HoldSubscription()
		}
		since := r.c.clock.Now()
		r.sub.setActive(true)
		modeChanged := r.awaitEnd(ctx, modeChange, closed)
		if ctx.Err() != nil {
			return nil
		}
		lasted := r.c.clock.Now().Sub(since) >= r.losses.Current()
		if lasted {
			r.losses.Reset()
		}
		inner := r.forget()
		if modeChanged {
			r.endHold()
			inner.Close()
			r.c.log.InfoContext(ctx, "matter.controller.interaction.sustain_recreating", r.nodeID(), slog.String("reason", "ICD operating mode change"))
			return r.recreating
		}
		// The subscription is inactive before its hold on the wakefulness ends,
		// so a Check-In found overdue then leaves the peer waiting for its
		// discovery. matter.js ends in the same state without fixing the order
		// (#setLive in #run, SustainedSubscription.ts:287-293 at 2fc8945be;
		// #onCheckInMissed, IcdClient.ts:800-814): by a count of its promise
		// hops, not by a run, it reports the subscription not live first.
		r.sub.setActive(false)
		r.endHold()
		r.c.log.InfoContext(ctx, "matter.controller.interaction.sustain_replacing", r.nodeID())
		if !lasted && !requiresAwait(r.sub.wakefulness()) {
			r.pause(ctx, r.losses, slog.String("reason", "subscription lost early"))
		}
		return r.replacing
	}
}

// awaitEnd waits until the live subscription closes or ctx ends, or the peer's
// operating mode changes, which it reports. For a peer without a wakefulness
// modeChange is nil, and the start of its registration is the change
// (SustainedSubscription.ts:459-508).
func (r *sustainRun) awaitEnd(ctx context.Context, modeChange, closed <-chan struct{}) (modeChanged bool) {
	if fed := r.st.node.PeerFed; modeChange == nil && fed != nil {
		signal := make(chan struct{}, 1)
		defer fed(func(id datatype.NodeID) {
			if id == r.sub.peer.NodeID {
				notify(signal)
			}
		})()
		// The registration may have landed before we listened for it. Then the
		// peer has a wakefulness now.
		if r.sub.wakefulness() != nil {
			return true
		}
		modeChange = signal
	}
	select {
	case <-modeChange:
		return true
	case <-closed:
	case <-ctx.Done():
	}
	return false
}

// request is the subscription's request for a new start. Every connection to a
// peer that must be awaited is the priority one, unless the caller pinned a
// network (SustainedSubscription.ts:145-149).
func (r *sustainRun) request(w *icd.PeerWakefulness) SubscribeRequest {
	req := r.sub.request
	req.Updated = r.updated
	if req.Network == "" && requiresAwait(w) {
		req.Network = priorityNetwork
	}
	return req
}

func (r *sustainRun) refresh(req SubscribeRequest) SubscribeRequest {
	return r.st.requestNewEvents(r.st.refreshed(req))
}

// subscribe establishes the underlying subscription, on a connection attempt
// without a timeout, and records it. closed gets a value when it closes.
func (r *sustainRun) subscribe(ctx context.Context, req SubscribeRequest) (closed <-chan struct{}, err error) {
	signal := make(chan struct{}, 1)
	req.Closed = func(context.Context) { notify(signal) }
	opts := unlimited(req.exchangeOptions())
	var inner *Subscription
	if r.c.attemptHook != nil {
		inner, err = r.c.attemptHook(ctx, req, opts)
	} else {
		inner, err = r.c.tracedAttempt(ctx, r.sub.peer, req, opts)
	}
	if err != nil {
		return nil, err
	}
	r.record(inner, inner.ID())
	return signal, nil
}

// unlimited is opts with a connection attempt that has no timeout.
func unlimited(opts clientpeer.ExchangeOptions) clientpeer.ExchangeOptions {
	opts.ConnectionTimeout = -1
	return opts
}

// forget takes the underlying subscription out of the sustained one, with its
// id, and returns it. That happens in the run's next step, not in the Closed
// callback of the underlying one: a goroutine that polls ID, MaxInterval or
// Active may see it for that long, and until ActiveChanged returns when that
// is running.
func (r *sustainRun) forget() *Subscription {
	inner := r.st.current()
	r.record(nil, NoSubscription)
	return inner
}

// endHold ends the subscription's hold on the peer's wakefulness. A Check-In
// that was due under it is missed now, and whoever is told judges the peer by
// the subscription: a lost one is set inactive before.
func (r *sustainRun) endHold() {
	if r.releaseHold != nil {
		r.releaseHold()
		r.releaseHold = nil
	}
}

func (r *sustainRun) record(inner *Subscription, id uint32) {
	r.st.mu.Lock()
	r.st.inner = inner
	r.st.mu.Unlock()
	r.sub.mu.Lock()
	r.sub.id = id
	r.sub.mu.Unlock()
}

// probe asks whether the peer still answers on its session. When it does not,
// the attempt that follows connects anew. A TCP session that is there has its
// connection, and nothing to probe (ClientInteraction.ts:1179-1183 at
// 2fc8945be).
func (r *sustainRun) probe(ctx context.Context) {
	if s := r.c.provider.Session(); s != nil && s.Transport() == route.TransportTCP {
		return
	}
	if !r.c.provider.VerifyReachability(ctx) && ctx.Err() == nil {
		r.c.log.InfoContext(ctx, "matter.controller.interaction.sustain_probe_failed", r.nodeID())
	}
}

// awaitAwake waits while a peer that must be awaited sleeps; the subscription
// is not active meanwhile.
func (r *sustainRun) awaitAwake(ctx context.Context, w *icd.PeerWakefulness) {
	if !requiresAwait(w) {
		return
	}
	if awake, next := w.AwakeSignal(); !awake {
		r.sub.setActive(false)
		r.awaitWake(ctx, w, next)
	}
}

// minCheckInWait is the shortest wait for a Check-In before the peer is asked
// without one. A peer with a short idle period may still space its Check-Ins
// out when none is answered, and one that is off needs no faster attempts.
const minCheckInWait = 5 * time.Minute

// awaitWake waits from next, a signal of w's, until one leaves the peer awake,
// a Check-In was missed, or ctx ends. Missed is one that did not come within
// [icd.PeerWakefulness.NextCheckInWithin], a whole idle period of the peer at
// least, nor within minCheckInWait. The attempt that follows is the only way back to a peer that lost its
// registration, or that finds no address for this controller: neither will ever
// send a Check-In. Ahead of matter.js, which waits without a limit
// (BD-Matter-SustainedSubscription-AwaitBounded).
func (r *sustainRun) awaitWake(ctx context.Context, w *icd.PeerWakefulness, next <-chan struct{}) {
	within := max(w.NextCheckInWithin(), minCheckInWait)
	missed := r.c.clock.NewTimer(within)
	defer missed.Stop()
	for awake := false; !awake; {
		select {
		case <-next:
			awake, next = w.AwakeSignal()
		case <-missed.C():
			r.c.log.InfoContext(ctx, "matter.controller.interaction.sustain_check_in_missed", r.nodeID(), slog.Duration("within", within))
			return
		case <-ctx.Done():
			return
		}
	}
}

// pause waits the next interval of retries, which the log gets with why.
func (r *sustainRun) pause(ctx context.Context, retries *clock.RetryIntervals, why slog.Attr) {
	r.c.sleep(ctx, r.nextRetry(ctx, retries, why))
}

// pauseUntilSession is pause for an attempt that failed: a session the peer
// gains meanwhile ends it, since the peer is back then and the pause may have
// grown to an hour. It lasts the schedule's first interval at least, so a peer
// that connects and refuses again and again is not asked without a pause. Ahead
// of matter.js, whose pause ends with its time alone
// (BD-Matter-SustainedSubscription-SessionEndsPause).
func (r *sustainRun) pauseUntilSession(ctx context.Context, retries *clock.RetryIntervals, why slog.Attr) {
	gained := make(chan struct{}, 1)
	if p, ok := r.c.provider.(sessionObserver); ok {
		defer p.onSessionAdded(func() { notify(gained) })()
	}
	retry := r.nextRetry(ctx, retries, why)
	began := clock.MonotonicOf(r.c.clock)
	over := r.c.clock.NewTimer(retry)
	defer over.Stop()
	select {
	case <-gained:
		r.c.log.InfoContext(ctx, "matter.controller.interaction.sustain_peer_returned", r.nodeID())
		least := min(retry, sustainRetries(r.st.opts.Retries).InitialInterval)
		if rest := least - (clock.MonotonicOf(r.c.clock) - began); rest > 0 {
			r.c.sleep(ctx, rest)
		}
	case <-over.C():
	case <-ctx.Done():
	}
}

// sessionObserver is a [Provider] whose peer can gain a session without the
// interaction asking for one.
type sessionObserver interface {
	onSessionAdded(fn func()) (stop func())
}

func (r *sustainRun) nextRetry(ctx context.Context, retries *clock.RetryIntervals, why slog.Attr) time.Duration {
	retry, _ := retries.Next()
	r.c.log.InfoContext(ctx, "matter.controller.interaction.sustain_retry", r.nodeID(), slog.Duration("retry", retry), why)
	return retry
}

func (r *sustainRun) newRetries() *clock.RetryIntervals {
	return sustainRetries(r.st.opts.Retries).Intervals(r.c.rand)
}

func (r *sustainRun) nodeID() slog.Attr { return slog.Uint64("node_id", uint64(r.sub.peer.NodeID)) }

// notify puts a value into signal unless one waits there.
func notify(signal chan<- struct{}) {
	select {
	case signal <- struct{}{}:
	default:
	}
}

// priorityNetwork is the network profile of a time-critical attempt
// (SustainedSubscription.ts:136).
const priorityNetwork = clientpeer.NetworkICDLit

// requiresAwait reports a peer whose interactions wait for its wake.
func requiresAwait(w *icd.PeerWakefulness) bool { return w != nil && w.RequiresAwait() }

// wakefulness is the peer's ICD wakefulness, read live on every use so a
// peer registered or flipped SIT⇄LIT later is honoured
// (SustainedSubscription.ts:160-162); nil for a peer that is no ICD.
func (s *Subscription) wakefulness() *icd.PeerWakefulness {
	if s.sustained.node.Wakefulness == nil {
		return nil
	}
	return s.sustained.node.Wakefulness()
}

// tracedAttempt is one sustained attempt's subscribe, a
// matter.im.subscribe client span of its own.
func (c *Interaction) tracedAttempt(ctx context.Context, peer exchange.PeerAddress, req SubscribeRequest, opts clientpeer.ExchangeOptions) (sub *Subscription, err error) {
	ctx, sp := c.trace().Start(ctx, contract.SpanIMSubscribe, contract.SpanClient)
	defer func() { endSubscribe(sp, sub, err) }()
	traceSubscribeRequest(sp, req)
	return c.subscribeOnce(ctx, sp, peer, req, opts, c.subs.addPeer)
}

// refreshed is the attempt's request as [SustainOptions].RefreshRequest
// rewrites it, the interval bounds and the attempt's own callbacks kept;
// without the hook the request as it is.
func (st *sustainedState) refreshed(req SubscribeRequest) SubscribeRequest {
	if st.opts.RefreshRequest == nil {
		return req
	}
	out := st.opts.RefreshRequest(req)
	out.Sustain = nil
	out.Updated, out.KeepaliveReceived, out.Closed = req.Updated, req.KeepaliveReceived, req.Closed
	out.MinIntervalFloor, out.MaxIntervalCeiling = req.MinIntervalFloor, req.MaxIntervalCeiling
	return out
}

// sleep waits d on the interaction's clock, or until ctx ends.
func (c *Interaction) sleep(ctx context.Context, d time.Duration) {
	wake := make(chan struct{})
	t := c.clock.AfterFunc(d, func() { close(wake) })
	defer t.Stop()
	select {
	case <-wake:
	case <-ctx.Done():
	}
}
