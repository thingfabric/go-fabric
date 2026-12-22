// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package subscription

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// maxSendInterval caps the publisher heartbeat so at least two reports
// fall inside the operational session manager's idle TTL
// (secure/operational.SessionIdleTimeout). See
// [Subscription.sendIntervalLocked] for why the cap exists;
// TestSendInterval_LongMaxIntervalStillBeatsSessionIdleTimeout drives
// the manager against that TTL so neither constant can drift out from
// under the other.
const maxSendInterval = 2 * time.Minute

// Subscription is one active commissioner-side subscription. The
// manager keeps these in a map keyed by ID; engine.Tick walks the
// map to drive reports. This file ports parts of matter.js
// packages/node/src/node/server/ServerSubscription.ts.
type Subscription struct {
	// reporting is set while a report for this subscription is on the
	// wire: the engine starts no second one until it completes, as
	// matter.js ServerSubscription #triggerSendUpdate defers an update
	// while #currentUpdatePromise is pending.
	reporting atomic.Bool
	// reportEnded, when non-nil, is closed when the reporting flag clears
	// or the subscription closes ([Subscription.endReport]): a flush that
	// waits for the report in flight wakes on it (review II,
	// R2-P6-bound-0517). Guarded by mu.
	reportEnded chan struct{}
	// ID is the bridge-allocated 32-bit subscription identifier
	// returned in SubscribeResponse (Matter §8.5.3.1).
	ID uint32
	// FabricIndex scopes the subscription to one fabric.
	FabricIndex datatype.FabricIndex
	// PeerNodeID is the commissioner node that owns the subscription.
	PeerNodeID datatype.NodeID
	// sessionID is the operational session id this subscription reports
	// on ([Subscription.CurrentSessionID]). [Manager.CloseSession] tears
	// down every subscription with a matching id. It changes when a newer
	// session of the subscriber supersedes it ([Manager.MoveSession]); it
	// is written under the manager's and the subscription's lock.
	sessionID datatype.SessionID

	// MinIntervalFloor / MaxIntervalCeiling come from the request
	// (Matter §8.5.2.1). The negotiated cadence the bridge advertises
	// is min == MinIntervalFloor, max == MaxIntervalCeiling clamped
	// to manager limits.
	MinIntervalFloor   uint16
	MaxIntervalCeiling uint16
	// KeepSubscriptions mirrors the request flag; affects how the
	// commissioner re-establishes after disconnect.
	KeepSubscriptions bool
	// AttributePaths the subscription covers. Wildcards are honored
	// by the engine via expansion at evaluation time.
	AttributePaths []im.ConcreteAttributePath
	// EventPaths the subscription is interested in (Matter §10.7.4.1
	// EventRequests). Wildcards work via Has* flags. Empty slice = no
	// event fan-out for this subscription.
	EventPaths []im.ConcreteEventPath

	// admitted orders the subscriptions by admission: the manager's
	// count when it admitted this one, so the lowest is a fabric's
	// oldest (connectedhomeip's GetTransactionStartGeneration,
	// src/app/InteractionModelEngine.cpp:1241 at 043d5633). Guarded by
	// the manager's mu.
	admitted uint64

	// sendIntervalOverride, when non-zero, replaces the derived heartbeat
	// cadence. Set only by [Manager.Restore], which re-creates a former
	// subscription with the send interval it negotiated in its first run
	// (matter.js ServerSubscription `useAsSendInterval`).
	sendIntervalOverride time.Duration

	// mu guards closed, deferredUntil, lastReport, pendingDirty, the
	// events* watermark and priming.
	mu sync.Mutex
	// priming is set while the subscription's priming report and
	// SubscribeResponse are still going out ([SubscribeArgs.Priming]);
	// the engine reports nothing for it until [Subscription.EndPriming].
	priming    bool
	lastReport time.Time
	// deferredUntil holds every report that carries data until then
	// (DelayReportData, [Subscription.DeferReports]); a keep-alive is not
	// held.
	deferredUntil time.Time
	pendingDirty  map[im.ConcreteAttributePath]struct{}
	// pendingLinks are the contexts of the changes that marked
	// pendingDirty, at most [maxReportLinks], in the order they came
	// ([Manager.OnAttributesChangedLinked]); they leave with the dirty
	// paths, as the links of the report that carries them.
	pendingLinks []context.Context
	// owedPaths are the attribute paths of a failed update
	// ([Subscription.RequeueAttributes]): owed to the next report, which
	// they do not ask for (review II, F-db021da0-3).
	owedPaths map[im.ConcreteAttributePath]struct{}
	// failedUpdates counts the requeues of failed updates: a flush that
	// waited for a report in flight sees whether it failed. An aborted
	// report's requeue ([Subscription.RequeueAbortedAttributes],
	// [Subscription.RequeueAbortedEvents]) does not count.
	failedUpdates uint64
	// The events the subscription owes are one number, not a queue: the
	// lowest unreported event number (eventsMin, valid while
	// eventsPending) and whether one of them asks for a report
	// (eventsUrgent: an urgent path of the subscriber covers it, it was
	// owed when the priming report ended, or the report that carried it
	// could not be sent). The report reads
	// the occurrences from the event log at drain time, so an event storm
	// under a long MinIntervalFloor costs a subscription nothing and the
	// log's own bound bounds it. Mirrors matter.js
	// packages/node/src/node/server/ServerSubscription.ts:391-394
	// (#handleAddedEvents keeps #outstandingEventsMinNumber) and :545-546
	// (#sendUpdate takes it and reads the log).
	eventsPending bool
	eventsMin     datatype.EventNumber
	eventsUrgent  bool
	// eventsReported is the highest event number a drain has handed out
	// (valid while eventsHaveReported): a firing at or below it was read
	// from the log by an earlier drain already — the bridge appends an
	// event before it fans it out — and is not owed again.
	eventsReported     datatype.EventNumber
	eventsHaveReported bool
	// primingEventsMax is the highest event number queued while the
	// subscription was priming ([Subscription.PrimedEvents]).
	primingEventsMax datatype.EventNumber
	closed           bool
	// leftSessionRequeue is set when the data of a report sent on a session
	// the subscription has left since ([Manager.MoveSession]) is owed again
	// uncounted ([Subscription.RequeueAbortedAttributes],
	// [Subscription.RequeueAbortedEvents]): the engine resends at once on
	// the new session ([Subscription.takeLeftSessionResend]).
	leftSessionRequeue bool
	// keepAliveOwed: the report that failed on the session the
	// subscription left was the send interval's, so its resend goes out
	// even when it carries nothing. Cleared by the next report that
	// carries the keep-alive.
	keepAliveOwed bool
}

// CurrentSessionID returns the id of the operational session the
// subscription reports on. It changes when a newer session of the
// subscriber supersedes that session ([Manager.MoveSession]). Mirrors
// matter.js packages/node/src/node/server/ServerSubscription.ts:214-219 at
// effbe2151 (the session getter).
func (s *Subscription) CurrentSessionID() datatype.SessionID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

// revokeReport undoes the report time work's pass stamped: the pass sent
// nothing, so it is no report. A stamp somebody else set meanwhile stays.
func (s *Subscription) revokeReport(work dueWork) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastReport.Equal(work.stamped) {
		s.lastReport = work.prev
	}
}

// markDirty records that an attribute path has a pending change. The
// caller wakes the engine ([Manager.wake]).
func (s *Subscription) markDirty(path im.ConcreteAttributePath) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.pendingDirty == nil {
		s.pendingDirty = make(map[im.ConcreteAttributePath]struct{})
	}
	s.pendingDirty[path] = struct{}{}
}

// maxReportLinks bounds the links one report keeps
// ([Subscription.markDirtyLinked]): the first changes since the last
// report, so a burst of changes costs a bounded span, not one link each
// (concept v16 §E).
const maxReportLinks = 8

// markDirtyLinked is [Subscription.markDirty] for every path of one
// change, made under link: link is kept for the next report's span while
// fewer than [maxReportLinks] are. A nil link is kept by none.
func (s *Subscription) markDirtyLinked(link context.Context, paths []im.ConcreteAttributePath) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.pendingDirty == nil {
		s.pendingDirty = make(map[im.ConcreteAttributePath]struct{}, len(paths))
	}
	for _, p := range paths {
		s.pendingDirty[p] = struct{}{}
	}
	if link != nil && len(s.pendingLinks) < maxReportLinks {
		s.pendingLinks = append(s.pendingLinks, link)
	}
}

// sendIntervalLocked computes the publisher-side heartbeat cadence.
// Caller must hold s.mu.
//
// Mirrors matter.js's `#determineSendingIntervals` formula in
// `packages/node/src/node/server/ServerSubscription.ts:273-295` at effbe2151
//
//	sendInterval = maxInterval / 2           // ideally half
//	if sendInterval < 60 s:
//	    sendInterval = max(MinIntervalFloor, maxInterval × 0.8)
//	if sendInterval < subscriptionMinInterval:   // the publisher's, 2 s by default
//	    sendInterval = subscriptionMinInterval
//
// The previous 5 s hard cap was an empirical workaround for a
// chip-tool `ExchangeContext` timeout observed at ~10.45 s — the
// audit found the workaround generates ~10× more wire traffic than
// matter.js for typical Apple subscription cadences (Apple
// negotiates ~max=60, so 48 s vs 5 s = ~10× delta) and likely
// triggers Apple's MTRDevice flood-protection heuristic. The proper
// fix for the chip exchange timeout is the per-chunk
// IM:StatusResponse wait applied separately; every chunk's StatusResponse
// resets the exchange's MRP timer.
//
// Randomisation window (by-design):
// matter.js adds `subscriptionRandomizationWindow * Math.random()` to
// the max interval the send interval is taken from
// (`packages/node/src/node/server/ServerSubscription.ts:329-346` at
// effbe2151, the term at :341; the send interval at :281) to
// distribute heartbeat traffic across a fleet of subscriptions that
// share the same JS event loop. chip (`src/app/ReadHandler.cpp:769`)
// does NOT apply any randomisation — it uses the negotiated
// MaxInterval directly. go-fabric follows the chip model: each
// subscription runs in an independent Go goroutine path and the
// shared-ticker architecture already provides natural phase scatter
// (subscriptions are created at different wall-clock offsets, so
// their lastReport stamps diverge organically). Per-subscription
// randomisation is therefore unnecessary and its omission is
// unobservable by any Matter commissioner. Documented in
// `notes/parity/by_design.md` §"Systematic Parity Run #02".
func (s *Subscription) sendIntervalLocked() time.Duration {
	if s.sendIntervalOverride > 0 {
		return s.sendIntervalOverride
	}
	maxInt := time.Duration(s.MaxIntervalCeiling) * time.Second
	if maxInt <= 0 {
		// Defensive: degenerate subscription — 30 s heartbeat so the
		// peer's keep-alive timer does not fire.
		return 30 * time.Second
	}

	send := maxInt / 2
	if send < time.Minute {
		// matter.js: if half-interval is under 1 minute (most Apple
		// Home subscriptions negotiate ~60 s max), use 0.8 ×
		// maxInterval so two retransmit attempts fit inside one
		// publisher cycle.
		eighty := time.Duration(float64(maxInt) * 0.8)
		floor := time.Duration(s.MinIntervalFloor) * time.Second
		send = max(floor, eighty)
	}
	// Upper clamp — a deliberate divergence from matter.js, which has no
	// cap because it never evicts idle operational sessions. This daemon
	// runs a 5-minute idle reaper on the operational session manager, and
	// on an otherwise quiet CASE session the heartbeat report (plus the
	// controller's ack) is the only thing that refreshes session
	// activity. A subscription that negotiated a long MaxIntervalCeiling
	// — the bridge accepts up to an hour — would otherwise have its
	// session reaped mid-cycle and be torn down every five minutes.
	// Keeping two heartbeats inside the TTL also survives one lost
	// report.
	if send > maxSendInterval {
		send = maxSendInterval
	}
	// Final clamp: never below the requested MinIntervalFloor
	// (commissioner-side rate limit) and never below matter.js's minimum
	// interval of 2 s (ServerSubscription.ts:288-293 at effbe2151,
	// #determineSendingIntervals; review II, R2-P4-imread-11).
	floor := time.Duration(s.MinIntervalFloor) * time.Second
	if send < floor {
		send = floor
	}
	if minSend := minGrantedIntervalSeconds * time.Second; send < minSend {
		send = minSend
	}
	return send
}

// minGrantedIntervalSeconds is the shortest MaxInterval a subscription is
// granted and the shortest interval its reports are sent at: matter.js
// packages/node/src/node/server/ServerSubscription.ts:72 at effbe2151,
// MIN_INTERVAL = Seconds(2).
const minGrantedIntervalSeconds = 2

// SendInterval returns the publisher heartbeat cadence the engine uses for
// this subscription — matter.js ServerSubscription.sendInterval.
func (s *Subscription) SendInterval() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sendIntervalLocked()
}

// close marks the subscription closed; the engine skips it on the
// next tick and the manager removes it.
func (s *Subscription) close() {
	s.mu.Lock()
	s.closed = true
	s.pendingDirty = nil
	s.pendingLinks = nil
	s.owedPaths = nil
	s.wakeReportWaitersLocked()
	s.mu.Unlock()
}

// endReport clears the reporting flag and wakes a flush waiting for it.
func (s *Subscription) endReport() {
	s.reporting.Store(false)
	s.mu.Lock()
	s.wakeReportWaitersLocked()
	s.mu.Unlock()
}

// reportEndedCh returns the channel the next [Subscription.endReport] or
// close closes.
func (s *Subscription) reportEndedCh() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reportEnded == nil {
		s.reportEnded = make(chan struct{})
	}
	return s.reportEnded
}

func (s *Subscription) wakeReportWaitersLocked() {
	if s.reportEnded != nil {
		close(s.reportEnded)
		s.reportEnded = nil
	}
}

// IsClosed reports whether [Close] was called.
func (s *Subscription) IsClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// touchLastReport stamps the report time without consuming what the
// subscription owes.
func (s *Subscription) touchLastReport(now time.Time) {
	s.mu.Lock()
	s.lastReport = now
	s.mu.Unlock()
}

// EndPriming marks the priming report and the SubscribeResponse as sent:
// the subscription is established, and its report cadence starts now.
// Changes marked dirty while it was priming stay queued and go out once
// MinInterval has elapsed, as matter.js reports what changed during the
// initial report afterwards (ServerSubscription.ts: the subscription is
// activated only once the initial report completed — activate() (:415)
// sets #sendUpdatesActivated,
// packages/node/src/node/server/ServerSubscription.ts:433 at effbe2151).
// The events fired in that window go with them, urgent or not: matter.js
// sends whatever is outstanding at activation, attribute changes and
// events alike (ServerSubscription.ts:447-449 at effbe2151). There they
// go at once; here they wait for MinIntervalFloor, as connectedhomeip
// holds the floor from the establishment: the priming done, the handler
// is registered with the scheduler at now (src/app/ReadHandler.cpp:249-259,
// reporting/ReportSchedulerImpl.cpp:93-111 at 043d5633), its
// mMinTimestamp = now + minInterval (reporting/ReportScheduler.h:141-147),
// it is reportable only from then (:120-125), a dirty handler inside the
// floor is scheduled for its end (ReportSchedulerImpl.cpp:190-204), and an
// urgent event waits too (reporting/Engine.cpp:1234). Owner decision 144
// keeps chip's floor (review II, F-db021da0-4, R2-P6-par-0779).
func (s *Subscription) EndPriming(now time.Time) {
	s.mu.Lock()
	s.priming = false
	s.lastReport = now
	if s.eventsPending {
		s.eventsUrgent = true
	}
	s.mu.Unlock()
}

// PrimedEvents records latest, the highest event number the priming
// report carried; called before [Subscription.EndPriming]. An event that
// fired while the subscription was priming and was read into that report
// is not owed again: what is owed starts after latest, and nothing is
// owed when no later event fired. Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:435-441 at effbe2151
// (activate: the outstanding number corrected to the latest seeded one
// plus one, or cleared — "We already sent out the latest event number").
// A priming report that carried no event does not call it. Review II,
// R2-P1-req2-03.
func (s *Subscription) PrimedEvents(latest datatype.EventNumber) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.eventsHaveReported || latest > s.eventsReported {
		s.eventsReported = latest
		s.eventsHaveReported = true
	}
	if !s.eventsPending || s.eventsMin > latest {
		return
	}
	if s.primingEventsMax > latest {
		s.eventsMin = latest + 1
		return
	}
	s.eventsPending = false
	s.eventsUrgent = false
}

// isPriming reports whether the subscription is still being established.
func (s *Subscription) isPriming() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.priming
}

// TouchLastReport is the exported counterpart of [touchLastReport].
// The bridge calls it right after the initial-report flush so the
// engine doesn't fire an immediate keep-alive on the next 250 ms tick
// (a subscription that never reported owes its keep-alive at once — see
// [Subscription.drainDue]).
func (s *Subscription) TouchLastReport(now time.Time) {
	s.touchLastReport(now)
}

// dueWork is what one report of a subscription carries.
type dueWork struct {
	// events are the owed events the subscription selects, in number
	// order; paths the changed attribute paths.
	events []im.EventReport
	paths  []im.ConcreteAttributePath
	// links are the contexts of the changes that marked paths
	// ([Report.Links]).
	links []context.Context
	// keepAlive: the send interval has elapsed since the last report, so
	// a report goes out even when it carries nothing.
	keepAlive bool
	// stamped is the time of the last report this pass set, prev the one
	// it replaced ([Subscription.revokeReport]).
	stamped, prev time.Time
	// sentOn is the session the subscription reported on when the pass
	// took its data: the session the report goes out on.
	sentOn datatype.SessionID
}

// drainDue decides whether a report of the subscription is due at now and
// takes what that report carries: the changed attribute paths and the
// owed events together, for one report. due is false when nothing is
// sent, and then nothing was taken but an event watermark that yielded no
// event.
//
// Mirrors matter.js packages/node/src/node/server/ServerSubscription.ts at
// effbe2151:
//
//   - A report is asked for by an attribute change (:380-382) or by an
//     event an urgent path of the subscriber covers (:396-398); an event
//     no urgent path covers is owed and asks for nothing.
//   - What was asked for waits for max(lastUpdateTime + minIntervalFloor,
//     deferredUntil) (#prepareDataUpdate, :464-473) — an urgent event as
//     an attribute change, whatever the event's priority.
//   - The send interval's pass (#startSendInterval, :480-485) sends
//     without being asked: what is owed, or a keep-alive when nothing is.
//   - One pass takes the attribute changes and the events' minimum number
//     together and stamps the time of the last report once (#sendUpdate,
//     :539-551).
//
// flush takes everything whatever the intervals, for the report of a
// fabric that leaves (#flush, :753-763); it sends no keep-alive.
//
// A pass that was asked for by an urgent event alone and finds no event
// to send — no source, the event gone from the log, none of the
// subscription's paths — is not a report: the time of the last report
// stays, so a dirty attribute past its floor and the keep-alive are not
// held back by a report that was never sent. The same holds for a pass
// whose data a sender filters down to nothing and does not send, which
// only the sender can see: [NothingForSubscriber] and
// [Subscription.revokeReport]. The bridge's sender sends the empty report
// instead and the pass counts (owner decision 169).
func (s *Subscription) drainDue(now time.Time, src EventSource, flush bool) (work dueWork, due bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return dueWork{}, false
	}
	return s.drainLocked(now, src, flush, false)
}

// dueIn is how long from now drainDue has nothing to send, by its rules. A
// subscription the engine passes over for the moment — its priming or a report
// of it is under way — is due now: what it owes after that is asked again at
// the next tick.
func (s *Subscription) dueIn(now time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.priming || s.reporting.Load() || s.keepAliveOwed || s.lastReport.IsZero() {
		return 0
	}
	since := now.Sub(s.lastReport)
	due := s.sendIntervalLocked() - since
	if len(s.pendingDirty) > 0 || (s.eventsPending && s.eventsUrgent) {
		floor := time.Duration(s.MinIntervalFloor)*time.Second - since
		due = min(due, max(floor, s.deferredUntil.Sub(now)))
	}
	return due
}

// drainLocked is [Subscription.drainDue] under s.mu. resend is the pass
// that resends at once what a report on a session the subscription left
// owed ([Subscription.takeLeftSessionResend]): it takes the owed data
// whatever MinIntervalFloor, unless a deferral holds it, and carries the
// keep-alive the failed report owed.
func (s *Subscription) drainLocked(now time.Time, src EventSource, flush, resend bool) (work dueWork, due bool) {
	takeData := flush
	if !flush {
		work.keepAlive = s.keepAliveOwed || s.lastReport.IsZero() || now.Sub(s.lastReport) >= s.sendIntervalLocked()
		asked := len(s.pendingDirty) > 0 || (s.eventsPending && s.eventsUrgent)
		floorOver := resend || s.lastReport.IsZero() || now.Sub(s.lastReport) >= time.Duration(s.MinIntervalFloor)*time.Second
		held := now.Before(s.deferredUntil)
		takeData = !held && (work.keepAlive || (asked && floorOver))
	}
	if takeData {
		work.events = s.takeEventsLocked(src)
		// The data of a failed update leaves with this report.
		for p := range s.owedPaths {
			if s.pendingDirty == nil {
				s.pendingDirty = make(map[im.ConcreteAttributePath]struct{}, len(s.owedPaths))
			}
			s.pendingDirty[p] = struct{}{}
		}
		s.owedPaths = nil
		work.paths = s.takeDirtyLocked()
		work.links, s.pendingLinks = s.pendingLinks, nil
	}
	if len(work.events) == 0 && len(work.paths) == 0 && !work.keepAlive {
		return dueWork{}, false
	}
	if work.keepAlive {
		s.keepAliveOwed = false
	}
	// A requeue counts as the left session's only for the report in
	// flight (takeLeftSessionResend): one this pass starts.
	s.leftSessionRequeue = false
	work.sentOn = s.sessionID
	work.stamped, work.prev = now, s.lastReport
	s.lastReport = now
	return work, true
}

// takeLeftSessionResend decides, after the report work was sent, whether
// it failed on a session the subscription has left since — its data owed
// again uncounted while the subscription reports on another session — and
// takes the report that resends it at once on the new one. A report that
// carried the keep-alive owes it to the resend. The resend is held by a
// deferral as any report is: then the owed data asks for the report the
// deferral's end lets through.
//
// Mirrors matter.js packages/node/src/node/server/ServerSubscription.ts
// :569-577 at effbe2151 (sentOn !== this.session: #requeueUpdate,
// #keepAliveOwed ||= !onlyWithData, #sendNextUpdateImmediately, no error
// count) and :612-624 (the loop sends the next update at once unless
// #deferredUntil holds it, onlyWithData = !#keepAliveOwed).
func (s *Subscription) takeLeftSessionResend(sent dueWork, now time.Time, src EventSource) (dueWork, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	left := s.leftSessionRequeue
	s.leftSessionRequeue = false
	if !left || s.closed || s.sessionID == sent.sentOn {
		return dueWork{}, false
	}
	if sent.keepAlive {
		s.keepAliveOwed = true
	}
	// What the failed report carried asks for a report now, not only for
	// the next one another cause starts.
	for p := range s.owedPaths {
		if s.pendingDirty == nil {
			s.pendingDirty = make(map[im.ConcreteAttributePath]struct{}, len(s.owedPaths))
		}
		s.pendingDirty[p] = struct{}{}
	}
	s.owedPaths = nil
	if s.eventsPending {
		s.eventsUrgent = true
	}
	return s.drainLocked(now, src, false, true)
}

// moveTo re-points the subscription at sessionID; the manager holds its
// own lock. A failure on the session it left says nothing about the new
// one: the requeue flag of a report sent before the move stays, the
// keep-alive owed by it too.
func (s *Subscription) moveTo(sessionID datatype.SessionID) {
	s.mu.Lock()
	s.sessionID = sessionID
	s.mu.Unlock()
}

// takeDirtyLocked hands out the dirty attribute paths in the priming
// report's order: by the first of the subscription's request paths that
// selects them, then ascending endpoint and cluster, then the cluster's
// attribute order ([im.CompareAttributeIDs]). Caller must hold s.mu.
//
// matter.js builds every update by running the subscription's request
// through AttributeSubscriptionResponse with the changed paths as a filter
// (packages/node/src/node/server/ServerSubscription.ts:898-906 at
// effbe2151): the request's paths in order
// (packages/protocol/src/action/server/AttributeReadResponse.ts:88-100),
// each walked as the priming report walks it — a deterministic order, the
// priming report's (review II, R2-P4-imread-10).
func (s *Subscription) takeDirtyLocked() []im.ConcreteAttributePath {
	if len(s.pendingDirty) == 0 {
		return nil
	}
	// Each path's first request-path index is taken once per drain, not in
	// every comparison: the sort runs under s.mu, which every markDirty
	// waits on, and a linear scan per comparison cost tens of
	// milliseconds for a large subscription (review II, R2-P6-bound-0507).
	type ranked struct {
		path  im.ConcreteAttributePath
		index int
	}
	rs := make([]ranked, 0, len(s.pendingDirty))
	for p := range s.pendingDirty {
		rs = append(rs, ranked{path: p, index: s.requestPathIndex(p)})
	}
	s.pendingDirty = nil
	slices.SortFunc(rs, func(x, y ranked) int {
		if c := cmp.Compare(x.index, y.index); c != 0 {
			return c
		}
		a, b := x.path, y.path
		if c := cmp.Compare(a.Endpoint, b.Endpoint); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Cluster, b.Cluster); c != 0 {
			return c
		}
		return im.CompareAttributeIDs(a.Cluster, a.Attribute, b.Attribute)
	})
	out := make([]im.ConcreteAttributePath, len(rs))
	for i, r := range rs {
		out[i] = r.path
	}
	return out
}

// requestPathIndex returns the index of the first of the subscription's
// request paths that selects p, or their count when none does.
func (s *Subscription) requestPathIndex(p im.ConcreteAttributePath) int {
	for i, sp := range s.AttributePaths {
		if pathMatches(sp, p) {
			return i
		}
	}
	return len(s.AttributePaths)
}

// queueEvent records that the event numbered number is owed to the
// subscriber: it lowers the watermark to number and, when urgent — an
// urgent path of the subscriber covers the event — asks for a report.
// Mirrors matter.js ServerSubscription.ts:388-402 at effbe2151
// (#handleAddedEvents: the number is kept for every event, :395-397, and
// #prepareDataUpdate runs only for an urgent one, :399-401); the minimum
// rather than the first number keeps a firing that lost a race to a later
// one in the report.
func (s *Subscription) queueEvent(number datatype.EventNumber, urgent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.eventsHaveReported && number <= s.eventsReported {
		return
	}
	if !s.eventsPending || number < s.eventsMin {
		s.eventsMin = number
	}
	if s.priming && number > s.primingEventsMax {
		s.primingEventsMax = number
	}
	s.eventsPending = true
	if urgent {
		s.eventsUrgent = true
	}
}

// eventUrgency reports whether one of the subscription's event paths
// covers path, and whether one that does is urgent. Mirrors matter.js
// ServerSubscription.ts:404-412 at effbe2151 (#sendEventUrgently: some
// request path with isUrgent whose endpoint, cluster and event are each
// absent or equal to the event's); the event's priority is not read.
func (s *Subscription) eventUrgency(path im.ConcreteEventPath) (selected, urgent bool) {
	for _, p := range s.EventPaths {
		if !p.Matches(path) {
			continue
		}
		selected = true
		if p.IsUrgent {
			return true, true
		}
	}
	return selected, false
}

// RequeueEvents owes the subscriber every selected event from number
// fromNumber on again: the reporter calls it when a report carrying
// them could not be sent. The events are owed, not due: they leave with
// the next report another cause starts — a change, an urgent event, the
// send interval — as [Subscription.RequeueAttributes]'s paths do.
// Mirrors matter.js at effbe2151: after a failed update it puts the
// attribute filter back through #addOutstandingAttributes, which only
// fills the set (packages/node/src/node/server/ServerSubscription.ts:630-640,
// :349-360), sets the event number back (:641-643) and schedules nothing
// — #prepareDataUpdate is called by the change handler (:383-385), an
// urgent event (:399-401) and the send-interval timer (:484-488), not
// there. It reported the retry once MinIntervalFloor had elapsed since the
// failed report (review II, F-db021da0-3).
//
// It counts one failed update: a flush that waited for the report sends
// nothing more ([Manager.FlushFabric]). A report that was aborted, not
// failed, is owed again with [Subscription.RequeueAbortedEvents].
func (s *Subscription) RequeueEvents(fromNumber datatype.EventNumber) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.failedUpdates++
	s.requeueEventsLocked(fromNumber)
}

// RequeueAbortedEvents is [Subscription.RequeueEvents] for a report that
// was aborted, not failed — the engine's stop, the subscription's or the
// session's close ended its wait, the peer did nothing wrong: the events
// are owed again the same way, but no failed update is counted, so a
// flush that waited for the report still sends what the subscription
// owes (review II, R2-P7-req-06, decision 274).
func (s *Subscription) RequeueAbortedEvents(fromNumber datatype.EventNumber) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.leftSessionRequeue = true
	s.requeueEventsLocked(fromNumber)
}

// requeueEventsLocked owes the events from fromNumber on again; s.mu is
// held.
func (s *Subscription) requeueEventsLocked(fromNumber datatype.EventNumber) {
	if !s.eventsPending || fromNumber < s.eventsMin {
		s.eventsMin = fromNumber
	}
	s.eventsPending = true
	if s.eventsHaveReported && s.eventsReported >= fromNumber {
		if fromNumber == 0 {
			s.eventsHaveReported = false
		} else {
			s.eventsReported = fromNumber - 1
		}
	}
}

// failedUpdateCount is the number of failed updates requeued so far.
func (s *Subscription) failedUpdateCount() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failedUpdates
}

// RequeueAttributes owes paths to the next report again: the reporter
// calls it when a report carrying them could not be sent. They do not ask
// for a report — the next one another cause starts takes them
// ([Subscription.RequeueEvents]; review II, F-db021da0-3).
//
// It counts one failed update: a flush that waited for the report sends
// nothing more ([Manager.FlushFabric]). A report that was aborted, not
// failed, is owed again with [Subscription.RequeueAbortedAttributes].
func (s *Subscription) RequeueAttributes(paths []im.ConcreteAttributePath) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.failedUpdates++
	s.requeueAttributesLocked(paths)
}

// RequeueAbortedAttributes is [Subscription.RequeueAttributes] for a
// report that was aborted, not failed — the engine's stop, the
// subscription's or the session's close ended its wait, the peer did
// nothing wrong: the paths are owed again the same way, but no failed
// update is counted, so a flush that waited for the report still sends
// what the subscription owes (review II, R2-P7-req-06, decision 274).
func (s *Subscription) RequeueAbortedAttributes(paths []im.ConcreteAttributePath) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.leftSessionRequeue = true
	s.requeueAttributesLocked(paths)
}

// requeueAttributesLocked owes paths to the next report again; s.mu is
// held.
func (s *Subscription) requeueAttributesLocked(paths []im.ConcreteAttributePath) {
	for _, p := range paths {
		if s.owedPaths == nil {
			s.owedPaths = make(map[im.ConcreteAttributePath]struct{})
		}
		s.owedPaths[p] = struct{}{}
	}
}

// takeEventsLocked hands out the events the subscription owes: it takes
// the watermark and reads the subscription's events from src. Number
// order and timestamps are the log's, the same as a Read answers
// (matter.js ServerSubscription.ts:912-925 at effbe2151 reads the
// occurrences from the events' minimum number on). Caller must hold s.mu.
func (s *Subscription) takeEventsLocked(src EventSource) []im.EventReport {
	if !s.eventsPending {
		return nil
	}
	minNumber := s.eventsMin
	s.eventsPending = false
	s.eventsUrgent = false
	if src == nil {
		return nil
	}
	records := src.Query(0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, minNumber)
	if len(records) == 0 {
		return nil
	}
	s.eventsReported = records[len(records)-1].Number
	s.eventsHaveReported = true
	out := make([]im.EventReport, 0, len(records))
	for _, rec := range records {
		if report := rec.Report(); s.selectsEvent(report.Path) {
			out = append(out, report)
		}
	}
	return out
}

// selectsEvent reports whether one of the subscription's event paths
// covers path.
func (s *Subscription) selectsEvent(path im.ConcreteEventPath) bool {
	for _, p := range s.EventPaths {
		if p.Matches(path) {
			return true
		}
	}
	return false
}

// deferSendSlack is how far before its send interval a deferral ends at
// the latest: matter.js ServerSubscription SEND_DELAY.
const deferSendSlack = 50 * time.Millisecond

// DeferReports holds the subscription's next report off by delay, once:
// matter.js ServerSubscription.deferReports, which an InvokeRequest's
// DelayReportData triggers. A deferral that is still running is only ever
// shortened, and none holds a report past the send interval after the
// last report (the keep-alive due then).
func (s *Subscription) DeferReports(now time.Time, delay time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	until := now.Add(delay)
	if !s.lastReport.IsZero() {
		if due := s.lastReport.Add(s.sendIntervalLocked() - deferSendSlack); due.Before(until) {
			until = due
		}
	}
	if s.deferredUntil.After(now) && s.deferredUntil.Before(until) {
		until = s.deferredUntil
	}
	s.deferredUntil = until
}

// selectsAnyEndpoint reports whether a path of the subscription selects
// one of endpoints, or every endpoint (matter.js
// ServerSubscription.selectsAnyEndpoint).
func (s *Subscription) selectsAnyEndpoint(endpoints map[datatype.EndpointNumber]bool) bool {
	for _, p := range s.AttributePaths {
		if !p.HasEndpoint || endpoints[p.Endpoint] {
			return true
		}
	}
	for _, p := range s.EventPaths {
		if !p.HasEndpoint || endpoints[p.Endpoint] {
			return true
		}
	}
	return false
}
