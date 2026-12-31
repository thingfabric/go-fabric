// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/secure/operational"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Errors of the bridge's unsolicited sends: sendUnsolicitedIM returns
// them to the report path that called it, and the OTA provider link, the
// BDX responder and the CASE initiator return them for their own sends.
var (
	// ErrUnsolicitedListenerMissing is returned when the bridge has no
	// UDP listener bound (Stop racing with a tick).
	ErrUnsolicitedListenerMissing = errors.New("bridge: unsolicited send: listener missing")
	// ErrUnsolicitedSessionMissing is returned when the operational
	// session backing a subscription is gone (peer disconnected; the
	// next manager tick reaps the subscription).
	ErrUnsolicitedSessionMissing = errors.New("bridge: unsolicited send: session missing")
	// ErrUnsolicitedEncrypt wraps an AES-CCM seal failure.
	ErrUnsolicitedEncrypt = errors.New("bridge: unsolicited send: encrypt")
)

// chunkStatusResponseExpectedProcessing and chunkStatusResponseBuffer
// are the two fixed terms of matter.js's maximum peer response time
// (packages/protocol/src/protocol/MRP.ts:55 DEFAULT_EXPECTED_PROCESSING_TIME,
// :61 PEER_RESPONSE_TIME_BUFFER); the third term is the summed MRP
// retransmission backoff, see [Bridge.chunkStatusResponseTimeout].
// chunkStatusResponseReliable is the term that replaces the backoff over a
// reliable connection (TCP, BLE): matter.js takes max(30 s, expected
// processing time) there (MRP.ts:90-92, :111-113 at 2fc8945be).
const (
	chunkStatusResponseExpectedProcessing = 2 * time.Second
	chunkStatusResponseBuffer             = 5 * time.Second
	chunkStatusResponseReliable           = 30 * time.Second
)

// maxPeerWaitInterval is the largest idle and active interval of a peer the
// wait for its StatusResponse counts with ([Bridge.chunkStatusResponseTimeout]):
// 15 s, the longest an intermittently connected device may sleep between two
// polls while it is not a LIT one (connectedhomeip kSitIcdSlowPollMaximum,
// src/app/icd/server/ICDConfigurationData.h:266-267 at 043d5633). A LIT one
// that subscribes is in its active mode. That it bounds this wait is this
// module's judgement; matter.js's wait has no term of the peer's at all. The
// retransmissions to the peer keep the intervals it stated.
const maxPeerWaitInterval = 15 * time.Second

// chunkStatusResponseTimeout bounds how long a chunk loop (Subscribe-
// Initial and Read-response) waits for the peer's IM StatusResponse on
// one ReportData chunk before abandoning the interaction — the ongoing
// report and the read and initial-report chunks. Takes matter.js's bound
// for this wait — MRP.maxPeerResponseTimeOf for a UDP/MRP session
// (MRP.ts:94-109 at 2fc8945be): this node's own retransmission schedule on
// its own session intervals, active at first and idle once the wait passes
// its active threshold, with its sender-side pad (maxResponseTimeOf,
// :198-224), plus the default expected processing time and the response
// buffer — and adds the formula's peer term, the peer's retransmission
// schedule, which matter.js leaves at 0 for this wait
// (packages/protocol/src/protocol/MessageExchange.ts:900-907 passes
// undefined for includeMaximumSendingTime, :904; MessageChannel.ts:239-240
// then hands no peerSessionParameters; MRP.ts:102 makes the term 0): the
// module's one timer runs from the send, not from the report's
// acknowledgement (notes/parity/by_design.md,
// BD-Matter-Subscription-ReportWaitBound).
//
// The peer's schedule is summed with matter.js's formula for a peer
// (MRP.ts:101-102, :198-224 at 2fc8945be): on the peer's idle interval,
// active interval and active threshold, starting active or idle as the
// peer is at the send, where the session lookup states them
// ([SessionLookup].PeerMRPSchedule), each interval counted with at most
// [maxPeerWaitInterval]; else on the spec idle default. Not in
// either term: the per-transmission margin a tracked send may carry
// (outboundMessage.margin, the OTA provider link's), which the backoff
// amplifies.
//
// Over a reliable connection (TCP, BLE) no retransmission runs: the bound
// is max(30 s, the expected processing time) plus the response buffer,
// 35 s, as matter.js's maxPeerResponseTimeOf for such a channel (MRP.ts:90-92,
// :111-113 at 2fc8945be). route is where the wait's message went (nil: a
// UDP peer).
func (b *Bridge) chunkStatusResponseTimeout(route peerRoute, sessionID datatype.SessionID) time.Duration {
	if !usesMRP(route) {
		return max(chunkStatusResponseReliable, chunkStatusResponseExpectedProcessing) + chunkStatusResponseBuffer
	}
	s, ok := b.peerSchedule(sessionID)
	if !ok {
		s.Idle = mrp.SessionIdleIntervalDefault
	}
	// Bounded: the intervals are the peer's own statement, any uint32 of
	// milliseconds, and must not decide how long the node waits for it.
	peer := maxScheduleTime(min(s.Idle, maxPeerWaitInterval), min(s.Active, maxPeerWaitInterval), s.Threshold, s.PeerActive, 0)
	local := b.cfg.SessionIntervals
	if local.Idle <= 0 {
		local.Idle = mrp.SessionIdleIntervalDefault
	}
	if local.Active <= 0 {
		local.Active = mrp.SessionActiveIntervalDefault
	}
	if local.ActiveThreshold <= 0 {
		local.ActiveThreshold = mrp.SessionActiveThresholdDefault
	}
	own := maxScheduleTime(local.Idle, local.Active, local.ActiveThreshold, true, b.LocalFixedMRPBackoff())
	return peer + own + chunkStatusResponseExpectedProcessing + chunkStatusResponseBuffer
}

// peerSchedule is the peer's MRP schedule the session lookup states for
// sessionID; the zero schedule and ok false when it states none, or one without
// its intervals.
func (b *Bridge) peerSchedule(sessionID datatype.SessionID) (s operational.PeerSchedule, ok bool) {
	b.mu.RLock()
	sessions := b.sessions
	b.mu.RUnlock()
	s, ok = sessions.PeerMRPSchedule(sessionID)
	if !ok || s.Idle <= 0 || s.Active <= 0 {
		return operational.PeerSchedule{}, false
	}
	return s, true
}

// maxScheduleTime is matter.js's maxResponseTimeOf (MRP.ts:198-224 at
// 2fc8945be): every transmission's maximum interval (full jitter) summed,
// on the active interval while active and the wait has not passed
// threshold, else on the idle one, each with pad added unamplified.
func maxScheduleTime(idle, active, threshold time.Duration, isActive bool, pad time.Duration) time.Duration {
	var wait time.Duration
	for n := 0; n <= mrp.MaxRetransmissions; n++ {
		if isActive && wait > threshold {
			isActive = false
		}
		base := idle
		if isActive {
			base = active
		}
		wait += mrp.BackoffDuration(base, n, func() float64 { return 1 }) + pad
	}
	return wait
}

// AttachSubscriptionManager wires the subscription manager that
// powers IM Subscribe. When set, inbound SubscribeRequest datagrams
// produce:
//
//  1. Initial ReportData (synchronous, with HasSubscription=true and
//     the freshly-allocated SubscriptionID).
//  2. SubscribeResponse carrying SubscriptionID + MaxInterval.
//
// The attach installs the bridge's [subscription.ReportSender] on m
// ([subscription.Manager.SetReportSender]): every report of the manager —
// the ongoing reports with their events and attribute changes, the
// keep-alives, the flush before a fabric or a session leaves — goes out
// through it, re-reading the values and shipping a fresh ReportData over
// the original commissioner session, looked up via
// [reporter.targets] (populated here on successful Subscribe).
// Nothing else is to wire: a manager built with
// subscription.NewManager(cfg, logger) and attached here reports
// everything.
//
// [Bridge.Start] requires a manager ([ErrSubscriptionManagerMissing]) and
// fixes it: from Start on the call returns [ErrRequiredPortFixed] and
// changes nothing. (A bridge without a manager would still stream a
// Subscribe's initial ReportData in full, with HasSubscription=false and
// SubscriptionID=0, and send no report after it: a successful subscribe
// and a device that never changes.)
func (b *Bridge) AttachSubscriptionManager(m *subscription.Manager) error {
	b.mu.Lock()
	if b.requiredPortFixedLocked() {
		b.mu.Unlock()
		return ErrRequiredPortFixed
	}
	b.subManager = m
	b.reports.attach(m)
	started, run := b.started, b.runGen
	b.mu.Unlock()
	// The host's value listeners are rewired onto m only while a run is
	// live: Stop detached them and keeps the topology, so a rewire on a
	// stopped bridge would register it with the host's notifiers again;
	// the next Start's assembly wires them. A Stop that sets in after the
	// wiring detaches what it finds; one that set in before the wiring was
	// installed missed it, so it goes again here — as in Reassemble. An
	// attach while Start runs is wired by Start once the run is started.
	if started {
		generation := b.rewireMeasurementListeners()
		b.mu.RLock()
		ended := b.runEndedLocked(&run)
		b.mu.RUnlock()
		if ended {
			b.detachListenersOfGeneration(generation)
		}
	}
	if m != nil {
		// A subscription owes events as a number; its report reads
		// them from the bridge's log (matter.js ServerSubscription.ts
		// :912-917 reads the occurrence store at send time).
		m.SetEventSource(b.eventLog)
		// The one hook every report goes through.
		m.SetReportSender(b.sendSubscriptionReport)
	}
	return nil
}

// sendSubscriptionReport is the bridge's [subscription.ReportSender]: a
// flush goes out as the flush's one ReportData ([Bridge.reportSubscriptionFlush]),
// a report with events as one ReportData of the events and the attribute
// changes due with them ([Bridge.reportEventsWith]), anything else
// as an attribute report, empty for a keep-alive
// ([Bridge.reportSubscription]). It sends a pass whose data is all filtered
// for the subscriber empty.
//
// With a tracer the report is a span of its own
// ([Bridge.sendSubscriptionReportTraced]).
func (b *Bridge) sendSubscriptionReport(ctx context.Context, sub *subscription.Subscription, r subscription.Report) {
	if b.obs.tracer.Load() != nil {
		b.sendSubscriptionReportTraced(ctx, sub, r)
		return
	}
	b.dispatchSubscriptionReport(b.withoutIMTrace(ctx), sub, r)
}

// dispatchSubscriptionReport sends r by its kind
// ([Bridge.sendSubscriptionReport]).
func (b *Bridge) dispatchSubscriptionReport(ctx context.Context, sub *subscription.Subscription, r subscription.Report) {
	switch {
	case r.Flush:
		b.reportSubscriptionFlush(ctx, sub, r.Events, r.Paths)
	case len(r.Events) > 0:
		b.reportEventsWith(ctx, sub, r.Events, func() []im.ConcreteAttributePath { return r.Paths })
	default:
		b.reportSubscription(ctx, sub, r.Paths)
	}
}

// currentPeerAddr returns the last authenticated source address seen on
// sessionID, falling back to fallback when none was recorded (session 0
// has no authenticated peer, and a test may plant a target without any
// inbound traffic). The record is written by the receive pipeline for
// every datagram that decrypts under the session.
func (b *Bridge) currentPeerAddr(sessionID datatype.SessionID, fallback peerRoute) peerRoute {
	if sessionID == 0 {
		return fallback
	}
	if r := foreignOf(fallback); r != nil && r.session.ID() == sessionID {
		return r // a session of another stack is its own route
	}
	if addr, ok := b.routes.peerAddr(sessionID); ok && addr != nil {
		return addr
	}
	return fallback
}

// handleSubscribeRequest is the Subscribe-opcode branch of the IM
// dispatcher. Exposed as a method so the receive-pipeline test can
// drive it without spinning up a real UDP listener.
//
// Orchestrates the Subscribe flow in four steps — each extracted into
// its own method in subscribe_dispatch.go (mirrors the ADR 0031 pattern
// for handleIMOpcode → receive_dispatch.go):
//  1. teardownForSubscribe — the KeepSubscriptions=false teardown, before
//     the request's refusals; registerSubscription — manager Subscribe.
//  2. primingMatches — reject a Subscribe that matches nothing.
//  3. streamPrimingReport — the priming report, generated chunk by chunk
//     (newPrimingSource, primingEvents), with a per-chunk ack wait.
//  4. sendSubscribeResponse — SubscribeResponse with piggyback ack + TouchLastReport.
//
// abandonPrimingSubscription closes a subscription whose priming report
// or SubscribeResponse did not go out: the controller never saw it
// established, and a priming subscription would otherwise sit silent in
// the manager until its session closed. It never became active, so it is
// released, not terminated: no row was persisted for it and the fabric is
// not re-announced, as the re-establishment unwinds the same state. A
// CASE peer that subscribes to nothing does not start one re-announcement
// per request.
func (b *Bridge) abandonPrimingSubscription(subID uint32) {
	if m := b.subscriptionManagerLocked(); m != nil && subID != 0 {
		_ = m.Release(subID)
	}
}

func (b *Bridge) handleSubscribeRequest(
	ctx context.Context,
	rx inbound,
	req im.SubscribeRequest,
) error {
	// The Subscribe request and its priming report are one request: one
	// materialisation per endpoint.
	dispatcher := b.requestDispatcher()
	if dispatcher == nil {
		// Topology not assembled — drop with debug log; commissioner
		// retries via MRP.
		b.logger.DebugContext(ctx, "matter.rx.im.subscribe.no_dispatcher",
			slog.String("src", srcString(rx.src)))
		return nil
	}
	return b.subscribeWith(ctx, dispatcher, rx, req)
}

// subscribeWith is [Bridge.handleSubscribeRequest] against dispatcher.
func (b *Bridge) subscribeWith(
	ctx context.Context,
	dispatcher im.Dispatcher,
	rx inbound,
	req im.SubscribeRequest,
) error {
	// The order is matter.js InteractionServer.handleSubscribeRequest's
	// at 2fc8945be: the path count (InteractionServer.ts:645-651), the
	// KeepSubscriptions=false teardown (:657-675), the request naming no
	// path (:677-682), the illegal paths (validateReadPaths, :709). A
	// request refused for naming no path or an illegal one has cost the
	// peer its subscriptions, as there.
	if len(req.AttributeRequests)+len(req.EventRequests) > im.MaxReadPaths {
		return b.rejectSubscribeStatus(ctx, rx, "path", contract.StatusPathsExhausted)
	}

	// The priming report waits for the peer's answer to each chunk; a
	// session already holding [maxChunkWaitsPerSession] such waits is
	// answered Busy before anything is registered or torn down. matter.js
	// has no such refusal; this module's own bound refuses side-effect
	// free, and the controller retries.
	release, claimed := b.claimChunkWait(ctx, rx.hdr.SessionID, true)
	if !claimed {
		return b.rejectSubscribeStatus(ctx, rx, "chunk_waits", contract.StatusBusy)
	}
	defer release()

	b.teardownForSubscribe(rx, req)

	// A Subscribe naming no attribute and no event paths at all is
	// InvalidAction — matter.js InteractionServer.ts:677-682 at 2fc8945be ("No
	// attributes or events requested").
	if len(req.AttributeRequests) == 0 && len(req.EventRequests) == 0 {
		return b.rejectSubscribeInvalidAction(ctx, rx, "empty")
	}

	// Reject illegal paths with a top-level InvalidAction StatusResponse
	// (wildcard cluster + concrete non-global attribute, or wildcard
	// cluster + concrete event) before building any report. Mirrors
	// matter.js InteractionServer.ts validateReadPaths (#3926, Matter
	// §8.4.3.2; :138, called for a subscribe at :709 at 2fc8945be), which
	// gates Read and Subscribe through the same check.
	if status := im.ValidateReadPaths(req.AttributeRequests, req.EventRequests); status != contract.StatusSuccess {
		return b.rejectSubscribeStatus(ctx, rx, "path", status)
	}

	// Stamp the FabricFiltered flag + requesting FabricIndex into the
	// context for the initial ReportData pass. Subscribe requests carry
	// FabricFiltered the same way ReadRequests do (Matter §10.7.4);
	// fabric-scoped cluster servers (OperationalCredentials.Fabrics,
	// AccessControl.ACL) must project their lists accordingly.
	// Mirrors matter.js InteractionServer.#prepareOnlineContext, which carries
	// the request's isFabricFiltered into the read context
	// (InteractionServer.ts:306-319, :833).
	// A path naming a node is answered for this node's id on the
	// session's fabric only. The priming report is read for the transport it
	// goes out on, as a Read is ([Bridge.sessionSubjectOn]); every later
	// report reads it again for its own route ([Bridge.reportSubject]).
	subSubject := b.sessionSubjectOn(rx.hdr.SessionID, req.FabricFiltered, rx.src)
	b.imTraceOf(ctx).noteSubject(subSubject)
	b.signalEndpointsNamed(pairsignal.OpSubscribe, rx.hdr.SessionID, func() []uint16 { return attributeEndpoints(req.AttributeRequests) })
	subFabricIndex, subSubjectNodeID := subSubject.Fabric, subSubject.NodeID
	subCtx, run := b.beginRead(ctx, subSubject, rx.hdr.SessionID)
	defer run.end()
	subCtx = withReadAuthority(subCtx, dispatcher)

	// A normal subscribe from this peer has begun: a re-establishment of
	// its former subscriptions still in flight must leave it alone.
	// Mirrors matter.js InteractionServer.handleSubscribeRequest emitting
	// subscriptionEstablishmentStarted(session.peerAddress) once the
	// request has passed its validation.
	if !subSubject.IsPASE() {
		b.noteSubscriptionEstablishmentStarted(subFabricIndex, subscriptionPeerNodeID(rx.hdr, subSubjectNodeID))
	}

	// The subscription is admitted, priming, before its initial data is
	// read: a change made while the data is collected marks it dirty and
	// goes out after the priming report, instead of falling between the
	// read and the admission unseen. matter.js attaches the subscription's
	// change handlers before it reads the initial report
	// (ServerSubscription.ts:751-759 sendInitialReport at 2fc8945be) and
	// clears the peer's other subscriptions before that
	// (InteractionServer.ts:657-672); the re-establishment after a restart
	// (subscription_reestablish.go) already admits first.
	sub, regErr := b.registerSubscription(rx, req, subSubject, func() bool { return b.primingMatches(subCtx, dispatcher, req) })
	if errors.Is(regErr, errNoPathMatches) {
		return b.rejectSubscribeInvalidAction(ctx, rx, "no_match")
	}
	if regErr != nil {
		// The manager refused the subscription (per-fabric quota, cadence
		// out of range, cadence inverted after clamp). The controller must
		// hear that as a StatusResponse: a SubscribeResponse would tell it
		// a subscription exists, and it would then wait forever for
		// reports the bridge never sends.
		return b.rejectSubscribeStatus(ctx, rx, "manager", subscribeRejectStatus(regErr))
	}
	var subID uint32 // 0 without a manager
	if sub != nil {
		subID = sub.ID
	}
	if st := reportStateOf(sub); st != nil {
		// The priming ends with the subscription too.
		run.endsWith(st.life) //nolint:contextcheck // an end of the read beside its ctx
	}
	stamp := im.ReportData{HasSubscription: sub != nil, SubscriptionID: subID}
	// No path leaves the subscription priming: unless its
	// SubscribeResponse went out, it is closed on the way out — a panic
	// the transport recovers above this handler included; the returns
	// below close it before they answer, a second close is a no-op. A priming
	// subscription is skipped by the KeepSubscriptions=false teardown and
	// the session replacement, so one left behind would hold its place in
	// the fabric's quota until its session closed.
	established := false
	defer func() {
		if !established {
			b.abandonPrimingSubscription(subID)
		}
	}()
	// A Subscribe whose (possibly wildcard) paths match zero attributes
	// AND zero events cannot be established — matter.js
	// ServerSubscription.ts:727-731 at 2fc8945be rejects it with InvalidAction, after
	// the admission above as there. The match is taken BEFORE
	// DataVersionFilter suppression, so a legitimately quiet re-subscribe
	// (all clusters cached) still establishes. It is decided before the
	// first chunk, by an expansion that stops at the first match.
	if !b.primingMatches(subCtx, dispatcher, req) {
		b.abandonPrimingSubscription(subID)
		return b.rejectSubscribeInvalidAction(ctx, rx, "no_match")
	}
	// The priming report is generated chunk by chunk: attribute reports in
	// request-path order, then the events.
	attributes := b.newPrimingSource(subCtx, dispatcher, req)
	var primed im.ReportData
	var events func() []im.EventReport
	if len(req.EventRequests) > 0 {
		events = func() []im.EventReport {
			primed.EventReports = b.primingEvents(subCtx, dispatcher, req, false)
			return primed.EventReports
		}
	}
	limits := b.chunkLimitsFor(rx.src, rx.hdr.SessionID)
	chunker := newReportChunker(b.logger, stamp, limits.budget, limits.hardCap, attributes.next, events).ForRead(subCtx, run.pass)
	// The priming report waits for the peer's StatusResponse per chunk,
	// which arrives on this session: hand its turn on. The wait ends with
	// the subscription too — a KeepSubscriptions=false request that
	// replaces it, its session's close.
	sessionturn.Leave(ctx)
	if err := b.streamPrimingReport(ctx, subscriptionEnded(sub), rx, chunker); err != nil {
		b.abandonPrimingSubscription(subID)
		return err
	}
	b.logger.DebugContext(ctx, "matter.tx.subscribe.initial_reports",
		slog.Int("subscription_id", int(subID)),
		slog.Int("initial_reports", attributes.reports))
	if err := b.sendSubscribeResponse(ctx, rx, req, subID, primed); err != nil {
		b.abandonPrimingSubscription(subID)
		return err
	}
	established = true
	// The subscription is active: record it for re-establishment after a
	// restart (matter.js SubscriptionsServer.#addSubscription, fired when
	// InteractionServer activates the subscription after its
	// SubscribeResponse).
	b.persistSubscription(ctx)
	return nil
}

// rejectSubscribeInvalidAction ships a top-level
// StatusResponse(InvalidAction) for a Subscribe that cannot be
// established (illegal paths, no paths, or zero matching paths) and
// discharges the owed MRP ack. stage tags the debug log line.
func (b *Bridge) rejectSubscribeInvalidAction(ctx context.Context, rx inbound, stage string) error {
	return b.rejectSubscribeStatus(ctx, rx, stage, contract.StatusInvalidAction)
}

// rejectSubscribeStatus ships a top-level StatusResponse carrying status
// for a Subscribe that cannot be established and discharges the owed MRP
// ack. stage tags the debug log line. status is the request's outcome on
// its span.
func (b *Bridge) rejectSubscribeStatus(ctx context.Context, rx inbound, stage string, status contract.Status) error {
	b.imTraceOf(ctx).noteStatus(status)
	return b.replyStatus(rx, "subscribe_"+stage, status)
}

// subscriptionManagerLocked is a small helper to read b.subManager
// under the bridge's RLock. It takes the lock itself: a caller that holds it
// deadlocks once a writer waits. Returns nil when no manager is wired.
func (b *Bridge) subscriptionManagerLocked() *subscription.Manager {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.subManager
}
