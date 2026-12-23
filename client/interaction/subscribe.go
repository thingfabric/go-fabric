// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/tlv"
)

// Subscription defaults. Mirrors matter.js
// packages/protocol/src/action/client/ClientInteraction.ts:120
// (SUBSCRIPTION_PROCESSING_TIME = 10 s), :184 (DEFAULT_MIN_INTERVAL_FLOOR =
// 1 s) and :192 (SUBSCRIPTION_MAX_INTERVAL_PUBLISHER_LIMIT = 60 min) at
// effbe2151.
const (
	SubscriptionProcessingTime            = 10 * time.Second
	DefaultMinIntervalFloor               = time.Second
	SubscriptionMaxIntervalPublisherLimit = 60 * time.Minute
)

// maxIntervalSeconds is UINT16_MAX, the range of both interval bounds in
// seconds (action/request/Subscribe.ts:46-60).
const maxIntervalSeconds = 0xFFFF

// Errors of Subscribe.
var (
	// ErrNoSubscriptions is a Subscribe on an interaction without a
	// registry (Config.Subscriptions).
	ErrNoSubscriptions = errors.New("interaction: no subscription registry")
	// ErrUncommissioned is a Subscribe to a peer without a peer address —
	// refused by matter.js too (ClientInteraction.ts:1039-1042 at effbe2151).
	ErrUncommissioned = errors.New("interaction: a peer without a fabric takes no subscription")
)

// SubscribeRequest is a subscription: what is asked of the peer, and who is
// told what it reports. With Sustain it is kept alive as well. It holds what
// matter.js divides between Subscribe (action/request/Subscribe.ts:18-63) and
// ClientSubscribe (subscription/ClientSubscribe.ts), with numeric paths.
type SubscribeRequest struct {
	// Attributes, Events, EventFilters, DataVersionFilters and
	// NoFabricFilter are a read's ([ReadRequest]).
	Attributes         []im.ConcreteAttributePath
	Events             []im.ConcreteEventPath
	EventFilters       []im.EventMinimumNumber
	DataVersionFilters []im.DataVersionFilter
	NoFabricFilter     bool
	// IncludeKnownVersions skips the version filters of the data the
	// client knows — in the first request and, for a sustained
	// subscription, in every later one it sends — so the peer sends every
	// value. Only a subscription through a node honours it — matter.js
	// ClientNodeInteraction's includeKnownVersions
	// (packages/node/src/node/client/ClientNodeInteraction.ts:111-124 at
	// effbe2151, :123-124), here controller/client's Node.Subscribe;
	// [Interaction.Subscribe] keeps no versions and sends
	// DataVersionFilters as given, as for a read ([ReadRequest]).
	IncludeKnownVersions bool
	// ClientRequest names the subscribe exchange's network profile and
	// margin; a sustained subscription's attempts take it, the priority
	// network aside (SustainedSubscription.ts:139-149).
	ClientRequest
	// ReplaceSubscriptions is keepSubscriptions false: our other
	// subscriptions with the peer are closed first and the peer is told to
	// drop its own (ClientInteraction.ts:1044-1056). keepSubscriptions defaults
	// to true (Subscribe.ts:44).
	ReplaceSubscriptions bool
	// MinIntervalFloor is the floor of the reporting interval; nil is
	// [DefaultMinIntervalFloor] (ClientInteraction.ts:1059).
	MinIntervalFloor *time.Duration
	// MaxIntervalCeiling is the ceiling; nil is
	// [SubscriptionMaxIntervalPublisherLimit]
	// (ClientInteraction.ts:1060).
	MaxIntervalCeiling *time.Duration
	// Updated receives each report with data, its chunks merged — the
	// priming report too. An error is a failure of the caller's own
	// processing: the priming report is answered INVALID_SUBSCRIPTION and
	// Subscribe returns the error (the subscription is abandoned, as a
	// cancelled establishment is); a later report is left unanswered and
	// the error logged; a sustained subscription logs it, warning once,
	// and keeps running. Mirrors matter.js's subscribe, whose updated
	// rejection fails the establishment (ClientSubscribeTest.ts:1276-1332
	// at effbe2151), and
	// SustainedSubscription.#deliver
	// (packages/protocol/src/action/client/subscription/SustainedSubscription.ts:339-352).
	//
	// Every callback that tells the caller something — Updated,
	// KeepaliveReceived, Closed, and of [SustainOptions] ActiveChanged and
	// MaxEventNumberChanged — gets the registry's handler base as ctx
	// ([SubscriptionsConfig].BaseContext, without its cancellation): the
	// values of the host's handler hook, never those of the context
	// Subscribe was called with, the priming report included, and no
	// cancellation, so a callback cannot be cut off by the subscriber's
	// own deadline (concept v15 §D, decision A6).
	Updated func(ctx context.Context, r *Report) error
	// KeepaliveReceived is called for an empty report (Subscribe.ts:33-37).
	KeepaliveReceived func(ctx context.Context)
	// Closed is called when the subscription closed (Subscribe.ts:28-31).
	Closed func(ctx context.Context)
	// Sustain, when set, keeps the subscription alive: when the underlying
	// subscription is lost it is re-established, the peer's reachability
	// verified first (ClientSubscribe.ts:16-21, SustainedSubscription.ts).
	// nil is a subscription that ends with its loss.
	Sustain *SustainOptions
}

// SustainOptions are how a subscription is kept alive
// ([SubscribeRequest].Sustain) and the hooks the layer above takes part
// with. The zero value retries on the default schedule and has no hook.
type SustainOptions struct {
	// Retries is the schedule it retries on: the attempts of one
	// establishment, and the pause before it replaces a subscription the
	// peer dropped before it lasted the current interval. It is merged
	// field by field over the default schedule (15 s, doubling, at most an
	// hour, a quarter of jitter): a zero field takes the default's field;
	// [NoMaximumInterval] and [NoJitter] say "none" where zero cannot. Its
	// Timeout and MaximumCount are not read: a sustained subscription is
	// retried until it is closed. The merged schedule is taken as
	// [clock.RetrySchedule] says (review II, R3-api-3580, owner decisions
	// 562, 566).
	Retries clock.RetrySchedule
	// BootstrapRead runs before an attempt until it succeeds — the hook of
	// bootstrapWithRead (SustainedSubscription.ts:209-223), which the node
	// layer fills; an error fails the attempt.
	BootstrapRead func(ctx context.Context) error
	// RefreshRequest rewrites the request before every attempt but the very
	// first and again right after a successful bootstrap read — matter.js
	// refreshRequest (subscription/ClientSubscribe.ts:32-39;
	// SustainedSubscription.ts:205-208, :221-222), which the node layer
	// fills to send its current DataVersionFilters and event minimum. It
	// gets the request without its Sustain and rewrites the paths and
	// filters; the interval bounds stay Subscribe's and the subscription
	// keeps its callbacks.
	RefreshRequest func(SubscribeRequest) SubscribeRequest
	// ActiveChanged is called when the subscription gains or loses its
	// underlying subscription (SustainedSubscription.ts:91-103).
	ActiveChanged func(ctx context.Context, active bool)
	// MaxEventNumberChanged is called with the new highest event number
	// once a report raised it, after Updated returned and before the report
	// counts as delivered; an error is logged and the subscription
	// continues. matter.js maxEventNumberChanged
	// (SustainedSubscription.ts:354-364).
	MaxEventNumberChanged func(ctx context.Context, number datatype.EventNumber) error
	// Wakefulness returns the peer's ICD wakefulness, nil while the peer is
	// no registered ICD — matter.js icdWakefulness
	// (ClientSubscribe.ts:51-56). It is asked again on every iteration, so a
	// peer registered later or flipped SIT⇄LIT is honoured live: while it
	// requires awaiting the subscription parks instead of retrying on a
	// timer, holds the wakefulness while subscribed, and recreates itself on
	// an operating-mode flip (SustainedSubscription.ts:116-337).
	Wakefulness func() *icd.PeerWakefulness
	// PeerFed registers fn for the start of a peer's ICD registration on the
	// fabric, with the peer's node id — matter.js peerFed
	// (SustainedSubscription.ts:600-605, FabricIcd peerFed); it returns the
	// unsubscribe. Only a subscription without a Wakefulness uses it: on the
	// peer's registration it is made anew, for the operating mode the
	// registration states.
	PeerFed func(fn func(peerNodeID datatype.NodeID)) (unsubscribe func())
}

// Interval returns d as a subscription interval bound.
func Interval(d time.Duration) *time.Duration { return &d }

// Subscribe subscribes on a fresh exchange. Mirrors matter.js
// ClientInteraction.subscribe
// (packages/protocol/src/action/client/ClientInteraction.ts:1021-1195 at
// effbe2151; review II, R2-P6-doc-2906):
//
//   - a request without paths is refused, more paths than the provider's
//     subscribePathsSupported only logged (ClientInteraction.ts:1024-1037);
//   - the peer must have a peer address (ClientInteraction.ts:1039-1042);
//   - ReplaceSubscriptions closes our subscriptions with the peer first
//     (ClientInteraction.ts:1044-1056);
//   - the intervals default to 1 s and 60 min, the ceiling may not be below
//     the floor (ClientInteraction.ts:1058-1069), and each is at most 65535 s
//     (Subscribe.ts:46-60);
//   - the attempt (ClientInteraction.ts:1071-1146): the request with the
//     intervals in seconds (ClientInteraction.ts:1090-1097), encoded to fit one message
//     (InteractionMessenger.ts:1262-1269); the priming report's chunks read
//     and acknowledged (ClientInteraction.ts:1099,
//     InteractionMessenger.ts:1038-1075) and handed to Updated; the
//     SubscribeResponse (ClientInteraction.ts:1102); an attempt that fails
//     is abandoned ([Interaction.abandonSubscription]); where the failure
//     leaves open whether the peer has the subscription, its report is
//     awaited and refused (ClientInteraction.ts:1103-1114);
//     the subscription registered by (peer, id), with the maximum peer
//     response time for the subscription processing time
//     (ClientInteraction.ts:1117-1131) — its liveness timeout the
//     maximum interval plus twice that time
//     (action/client/subscription/PeerSubscription.ts:43-45).
//
// ctx bounds the establishment of a plain subscription. A sustained one
// (Sustain) is returned at once and establishes itself on its own until
// closed (ClientInteraction.ts:1160-1186).
//
// With a tracer the call is a matter.im.subscribe client span; a
// sustained subscription's span ends with the call, and each of its
// attempts is a span of its own (concept v16 §E).
func (c *Interaction) Subscribe(ctx context.Context, req SubscribeRequest) (sub *Subscription, err error) {
	ctx, sp := c.trace().Start(ctx, contract.SpanIMSubscribe, contract.SpanClient)
	defer func() { endSubscribe(sp, sub, err) }()
	traceSubscribeRequest(sp, req)
	paths := len(req.Attributes) + len(req.Events)
	if paths == 0 {
		return nil, fmt.Errorf("%w: a subscription needs an attribute or event path", ErrMalformedRequest)
	}
	// Mirrors matter.js packages/protocol/src/action/client/ClientInteraction.ts:1028-1032
	// at effbe2151 (subscribe): the loop of a sustained subscription connects
	// again after a loss, which RequireExistingSession forbids.
	if req.Sustain != nil && req.RequireExistingSession {
		return nil, fmt.Errorf("%w: Sustain connects after each loss and excludes RequireExistingSession", ErrMalformedRequest)
	}
	if paths > c.provider.SubscribePathsSupported() {
		c.log.InfoContext(ctx, "matter.controller.interaction.subscribe_paths", slog.Int("paths", paths), slog.Int("supported", c.provider.SubscribePathsSupported()))
	}
	peer, ok := c.provider.PeerAddress()
	if !ok {
		return nil, ErrUncommissioned
	}
	if c.subs == nil {
		return nil, ErrNoSubscriptions
	}
	// A closed interaction establishes nothing: a sustained subscription
	// would otherwise retry for ever against it (ClientInteraction.ts:294-299
	// at effbe2151 closes only what it established before).
	c.closeMu.Lock()
	closed := c.closed
	c.closeMu.Unlock()
	if closed != nil {
		return nil, closed
	}
	floor, ceiling := DefaultMinIntervalFloor, SubscriptionMaxIntervalPublisherLimit
	if req.MinIntervalFloor != nil {
		floor = *req.MinIntervalFloor
	}
	if req.MaxIntervalCeiling != nil {
		ceiling = *req.MaxIntervalCeiling
	}
	for _, d := range []time.Duration{floor, ceiling} {
		if d < 0 || d/time.Second > maxIntervalSeconds {
			return nil, fmt.Errorf("%w: interval %v is out of range", ErrMalformedRequest, d)
		}
	}
	if ceiling < floor {
		return nil, fmt.Errorf("%w: maxIntervalCeiling (%v) is less than minIntervalFloor (%v)", ErrMalformedRequest, ceiling, floor)
	}
	if req.ReplaceSubscriptions {
		for _, s := range c.subs.Active() {
			if s.peer == peer {
				c.log.DebugContext(ctx, "matter.controller.interaction.subscription_replaced", slog.Uint64("subscription_id", uint64(s.ID())))
				s.Close()
			}
		}
	}
	if req.Sustain != nil {
		return c.sustain(peer, req, floor, ceiling)
	}
	// The subscription joins the peer index and the active set in one
	// registration, so no Close falls between the two and leaves a closed
	// subscription in the active set (review II, R2-C2-conc-2101).
	return c.subscribeOnce(ctx, sp, peer, req, floor, ceiling, req.exchangeOptions(), func(s *Subscription) {
		c.subs.addPeer(s)
		c.subs.addActive(s)
	})
}

// traceSubscribeRequest sets a subscribe span's request attributes.
func traceSubscribeRequest(sp tracing.Span, req SubscribeRequest) {
	if !sp.Recording() {
		return
	}
	sp.SetAttributes(
		slog.Int(contract.TracePaths, len(req.Attributes)),
		slog.Int(contract.TraceEventPaths, len(req.Events)),
		slog.Bool(contract.TraceFabricFiltered, !req.NoFabricFilter),
	)
	if len(req.Attributes) == 1 && len(req.Events) == 0 {
		traceAttributePath(sp, req.Attributes[0])
	}
}

// endSubscribe ends a subscribe span: the established subscription's id
// and negotiated maximum interval — none for a sustained subscription,
// whose attempts' spans carry them — or the client rule's failure.
func endSubscribe(sp tracing.Span, sub *Subscription, err error) {
	if sub != nil && sub.sustained == nil && sp.Recording() {
		sp.SetAttributes(
			slog.Uint64(contract.TraceSubscriptionID, uint64(sub.ID())),
			slog.Int(contract.TraceMaxInterval, int(sub.MaxInterval()/time.Second)),
		)
	}
	endClient(sp, err)
}

// subscribeOnce is the attempt of ClientInteraction.ts:1071-1146; add registers the
// established subscription (see register). sp is the attempt's span,
// which takes the exchange's attributes and the interval floor.
func (c *Interaction) subscribeOnce(ctx context.Context, sp tracing.Span, peer exchange.PeerAddress, req SubscribeRequest, floor, ceiling time.Duration, opts ExchangeOptions, add func(*Subscription)) (*Subscription, error) {
	if sp.Recording() {
		sp.SetAttributes(slog.Int(contract.TraceMinInterval, int(floor/time.Second)))
	}
	m, ctx, err := c.begin(ctx, opts)
	if err != nil {
		return nil, err
	}
	traceExchange(sp, m.x)
	abandoned := false
	defer func() {
		if !abandoned {
			m.close()
		}
	}()
	// Fitted to the exchange's session, after the exchange chose it
	// (InteractionMessenger.ts:1205-1223, W4-ctlim-11).
	payload, allFiltersSent, err := encodeFittingAll(subscribeRequest(im.SubscribeRequest{
		KeepSubscriptions:  !req.ReplaceSubscriptions,
		MinIntervalFloor:   uint16(floor / time.Second),   //nolint:gosec // bounded to 65535 s by Subscribe
		MaxIntervalCeiling: uint16(ceiling / time.Second), //nolint:gosec // bounded to 65535 s by Subscribe
		AttributeRequests:  req.Attributes,
		EventRequests:      req.Events,
		EventFilters:       req.EventFilters,
		FabricFiltered:     !req.NoFabricFilter,
		DataVersionFilters: req.DataVersionFilters,
	}), m.x.Session().MaxPayloadSize())
	if err != nil {
		return nil, err
	}
	// A failed establishment is abandoned, not dropped. For all we know the
	// peer has the request, made a subscription of it and is about to report
	// on it. Only an error it answered with, a peer out of reach or a closed
	// session rules that out (ClientInteraction.ts:1103-1114 at effbe2151).
	fail := func(err error) (*Subscription, error) {
		awaitReport := !errors.Is(err, exchange.ErrTransient) && !errors.Is(err, exchange.ErrNetwork) &&
			!errors.Is(err, exchange.ErrRetransmissionLimit) && !errors.Is(err, exchange.ErrSessionClosed) && !isStatusError(err)
		if awaitReport || m.reportAwaitsStatus {
			abandoned = true
			//nolint:contextcheck // the abandonment outlives the caller's ctx and ends with the interaction's closing (ClientInteraction.ts:1285-1300)
			go func() {
				defer m.close()
				c.abandonSubscription(m, awaitReport)
			}()
		}
		return nil, c.closedCause(ctx, err)
	}
	if err := m.send(ctx, im.OpcodeSubscribeRequest, payload, 0); err != nil {
		return fail(err)
	}
	a := newAssembler(c.log)
	a.report.Session = m.x.Session()
	if err := readDataReports(ctx, c.log, m, nil, nil, func(rd *im.ReportData) error { //nolint:contextcheck // Updated gets the handler base, not the subscribe call's ctx (concept v15 §D, A6)
		a.add(rd)
		if !rd.MoreChunkedMessages && req.Updated != nil {
			return req.Updated(c.subs.BaseContext(), a.report)
		}
		return nil
	}); err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	msg, err := m.next(ctx, im.OpcodeSubscribeResponse, 0)
	if err != nil {
		return fail(err)
	}
	resp, err := im.UnmarshalSubscribeResponseTLV(tlv.NewDecoder(msg.Payload))
	if err != nil {
		return nil, fmt.Errorf("%w: SubscribeResponse: %w", ErrUnexpectedMessage, err)
	}
	sub := c.subs.newSubscription(peer, req, c.log)
	sub.id, sub.maxInterval = resp.SubscriptionID, resp.MaxInterval
	sub.maxPeerResponseTime = c.provider.MaximumPeerResponseTime(SubscriptionProcessingTime, false)
	// Mirrors matter.js ClientInteraction.ts:1088-1097, :1128 at effbe2151.
	sub.compactPriming = primesCompactly(req, allFiltersSent)
	if err := c.register(sub, add); err != nil {
		return nil, err
	}
	c.log.InfoContext(ctx, "matter.controller.interaction.subscribed",
		slog.Uint64("subscription_id", uint64(resp.SubscriptionID)), slog.Int("max_interval", int(resp.MaxInterval)), slog.Duration("timeout", sub.timeout()))
	return sub, nil
}

// abandonSubscription ends an abandoned establishment on the peer —
// InteractionMessenger.abandonSubscription (InteractionMessenger.ts:1171-1192
// at effbe2151) under the interaction's closing: a report whose status is
// owed is answered INVALID_SUBSCRIPTION; otherwise, with awaitReport, the
// next report is awaited and answered so. A failure is logged only.
func (c *Interaction) abandonSubscription(m *messenger, awaitReport bool) {
	ctx := c.abort
	id := m.reportSubscriptionID
	if !m.reportAwaitsStatus {
		if !awaitReport {
			return
		}
		msg, err := m.x.Next(ctx, exchange.ReceiveOptions{})
		if err != nil {
			c.log.DebugContext(ctx, "matter.controller.interaction.abandoned_not_terminated", slog.Any("err", err))
			return
		}
		if msg.ProtocolID != im.InteractionModelProtocolID || msg.Opcode != im.OpcodeReportData {
			return
		}
		if rd, err := decodeReport(msg.Payload); err == nil {
			id = rd.SubscriptionID
		}
	}
	m.reportAwaitsStatus = false
	// Sent once even while closing; the closing ends only the wait for
	// its acknowledgement and the retransmissions (ackWaitAbort,
	// InteractionMessenger.ts:1184, MessageExchange.ts:125-130).
	if err := m.sendInvalidSubscription(ctx.Done()); err != nil {
		c.log.DebugContext(ctx, "matter.controller.interaction.abandoned_not_terminated", slog.Uint64("subscription_id", uint64(id)), slog.Any("err", err))
		return
	}
	c.log.DebugContext(ctx, "matter.controller.interaction.abandoned_terminated", slog.Uint64("subscription_id", uint64(id)))
}

// isStatusError reports a StatusResponse the peer sent in place of the
// expected message — matter.js ReceivedStatusResponseError.
func isStatusError(err error) bool {
	var se *StatusError
	return errors.As(err, &se)
}

// primesCompactly guesses from req alone that its priming report is small.
// For the attributes that takes concrete paths only, or DataVersionFilters
// the request had room for (allFiltersSent); for the events, none asked for
// or an EventFilter. Neither the size of a value counts nor whether a filter
// is for a cluster of the paths. Mirrors matter.js primesCompactly
// (packages/protocol/src/action/client/ClientInteraction.ts:82-99 at
// effbe2151).
func primesCompactly(req SubscribeRequest, allFiltersSent bool) bool {
	attributesCompact := true
	for _, p := range req.Attributes {
		if !p.HasEndpoint || !p.HasCluster || !p.HasAttribute {
			attributesCompact = false
			break
		}
	}
	attributesCompact = attributesCompact || (allFiltersSent && len(req.DataVersionFilters) > 0)
	eventsCompact := len(req.Events) == 0 || len(req.EventFilters) > 0
	return attributesCompact && eventsCompact
}

// subscribeRequest is a SubscribeRequest whose DataVersionFilters
// #encodeReadingRequest may shorten (InteractionMessenger.ts:1262-1269).
type subscribeRequest im.SubscribeRequest

func (r subscribeRequest) encode(filters []im.DataVersionFilter) ([]byte, error) {
	req := im.SubscribeRequest(r)
	req.DataVersionFilters = filters
	enc := tlv.NewEncoder()
	req.MarshalTLV(enc)
	return enc.Bytes()
}

func (r subscribeRequest) filters() []im.DataVersionFilter { return r.DataVersionFilters }
