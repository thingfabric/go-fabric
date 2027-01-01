// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
)

// peerKey is matter.js's PeerAddress: (fabric index, node id).
type peerKey struct {
	fabricIndex datatype.FabricIndex
	nodeID      datatype.NodeID
}

// noteSubscriptionEstablishmentStarted is the Go form of matter.js
// InteractionServer.subscriptionEstablishmentStarted: a normal subscribe
// from the peer has begun, so its former subscriptions are left alone — the
// attempt that runs for them and every later one.
func (b *Bridge) noteSubscriptionEstablishmentStarted(fabricIndex datatype.FabricIndex, nodeID datatype.NodeID) {
	if nodeID != 0 {
		b.resumption.former.peerSubscribes(peerKey{fabricIndex: fabricIndex, nodeID: nodeID})
	}
}

// ReestablishResult reports what [Bridge.ReestablishFormerSubscriptions]
// did.
type ReestablishResult struct {
	// Former is the number of former subscriptions considered.
	Former int
	// Reestablished lists the ids that run again.
	Reestablished []uint32
}

// errPeerGone marks a re-establishment failure that says the peer cannot
// be reached; the remaining subscriptions of the peer are not attempted.
var errPeerGone = errors.New("bridge: peer unreachable while re-establishing")

// errNotNow marks a re-establishment failure of this node's own that passes and
// says nothing about the subscription: it stays a former one, and so do the
// peer's others, which would fail alike.
var errNotNow = errors.New("bridge: no subscription is re-established now")

// ReestablishFormerSubscriptions re-establishes the former subscriptions —
// those of the previous run, loaded at [Bridge.Start], and those this run gave
// up because the peer did not answer — towards the controllers that
// held them. For each peer it obtains a CASE session — opening one as the
// initiator, within [subscription.ReestablishTimeout] — then re-creates
// each subscription under its old id and sends its priming report on a
// fresh exchange, without a SubscribeResponse: the controller still
// believes the subscription exists.
//
// Mirrors matter.js SubscriptionsServer.reestablishFormerSubscriptions
// (packages/node/src/behavior/system/subscriptions/SubscriptionsServer.ts):
// peers are handled in parallel, a peer that begins a normal subscribe
// meanwhile is skipped, a peer's subscriptions are tried newest first and its
// loop stops at a transport failure or an InvalidSubscription answer; the
// store is put back into creation order afterwards.
//
// Unlike there, a peer that is not reached keeps its former subscriptions, in
// this run and in the store, and the bridge tries again by itself after growing
// pauses ([formerRetryPause]), as chip does. It stops when the peer
// subscribes anew, when its fabric is removed, when the peer does not know the
// subscription, after the last attempt and with [Bridge.Stop], which leaves them
// to the next run. Without an initiator or a resolver there is no way to a peer
// and nothing is kept.
//
// A host calls it once its CASE identities are loaded and before it
// announces its operational records; matter.js runs it in
// CommissioningServer before enterOperationalMode. A later call makes the next
// attempt at once. Nothing here fails the bridge.
func (b *Bridge) ReestablishFormerSubscriptions(ctx context.Context) ReestablishResult {
	if _, enabled := b.resumption.persistence(); !enabled {
		return ReestablishResult{}
	}
	return b.reestablishPeers(ctx, b.resumption.former.claimAll())
}

// reestablishPeers makes one attempt for each of peers, which the caller claimed.
func (b *Bridge) reestablishPeers(ctx context.Context, peers []*formerPeer) ReestablishResult {
	former := 0
	for _, p := range peers {
		former += len(b.resumption.former.records(p))
	}
	order := b.creationOrder(peers)
	var (
		// mu guards done, which the per-peer goroutines append their
		// re-established ids to.
		mu   sync.Mutex
		done []uint32
		wg   sync.WaitGroup
	)
	for _, p := range peers {
		wg.Go(func() {
			var ids []uint32
			var failure error
			b.contain("subscription_reestablish", func() { ids, failure = b.reestablishPeer(ctx, p) })
			b.endAttempt(ctx, p, failure)
			mu.Lock()
			done = append(done, ids...)
			mu.Unlock()
		})
	}
	wg.Wait()
	if former == 0 {
		b.logger.DebugContext(ctx, "matter.subscription.reestablish.none")
		return ReestablishResult{}
	}
	b.restoreCreationOrder(ctx, order)
	b.forgetGoneRows(ctx)

	idStrs := make([]string, 0, len(done))
	for _, id := range done {
		idStrs = append(idStrs, strconv.FormatUint(uint64(id), 10))
	}
	b.logger.InfoContext(ctx, "matter.subscription.reestablished",
		slog.Int("reestablished", len(done)),
		slog.Int("former", former),
		slog.String("ids", strings.Join(idStrs, ",")))
	return ReestablishResult{Former: former, Reestablished: done}
}

// endAttempt ends an attempt for p that failed with failure, nil when the peer was
// reached, and begins the pause before the next one.
func (b *Bridge) endAttempt(ctx context.Context, p *formerPeer, failure error) {
	attrs := []any{
		slog.Int("fabric_index", int(p.key.fabricIndex)), slog.Uint64("node_id", uint64(p.key.nodeID)),
		slog.Any("err", failure),
	}
	if gaveUp := b.resumption.former.finish(p); len(gaveUp) > 0 {
		b.logger.InfoContext(ctx, "matter.subscription.reestablish.gave_up",
			append(attrs, slog.Int("count", len(gaveUp)), slog.Int("max_attempts", formerRetryLimit))...)
		return
	}
	pause, retries, ok := b.armFormer(p)
	if !ok {
		return
	}
	// The first failure is the news; its repeats are not.
	level := slog.LevelDebug
	if retries == 0 {
		level = slog.LevelInfo
	}
	b.logger.Log(ctx, level, "matter.subscription.reestablish.retry",
		append(attrs, slog.Int("attempt", retries), slog.Duration("retry_in", pause))...)
}

// reestablishPeer runs one attempt for p and returns what runs again, and why the
// peer was not reached when it was not.
func (b *Bridge) reestablishPeer(ctx context.Context, p *formerPeer) ([]uint32, error) {
	f := &b.resumption.former
	recs := f.records(p)
	if len(recs) == 0 {
		b.logger.DebugContext(ctx, "matter.subscription.reestablish.skip_peer",
			slog.Int("fabric_index", int(p.key.fabricIndex)), slog.Uint64("node_id", uint64(p.key.nodeID)))
		return nil, nil
	}
	connCtx, cancel := clock.WithTimeout(ctx, b.clk(), subscription.ReestablishTimeout)
	link, err := b.formerPeerLink(connCtx, p)
	cancel()
	if errors.Is(err, ErrCaseInitiatorMissing) || errors.Is(err, ErrOperationalResolverMissing) {
		f.drop(p, func(uint32) bool { return true })
	}
	if err != nil {
		return nil, err
	}

	var ok []uint32
	// From the last saved record to the first, the reverse of the store's
	// order: the loop stops at the first record the peer refuses, and the
	// chance that it still knows one falls with the record's age. As matter.js
	// SubscriptionsServer.ts:323-325 at 2fc8945be
	// (`peerSubscriptions.reverse()`);
	for _, rec := range slices.Backward(recs) {
		// A stopped bridge sends no first chunk of another record: the
		// re-establishment lives as long as the bridge (its handler
		// context, which Stop cancels), not as long as ctx. A peer that
		// subscribed meanwhile, or whose fabric went, has none left.
		if b.handlerContext().Err() != nil || len(f.records(p)) == 0 {
			return ok, nil
		}
		err := b.establishFormerSubscription(ctx, rec, link)
		if err == nil {
			ok = append(ok, rec.SubscriptionID)
			continue
		}
		b.logger.DebugContext(ctx, "matter.subscription.reestablish.failed",
			slog.Int("subscription_id", int(rec.SubscriptionID)),
			slog.Uint64("node_id", uint64(p.key.nodeID)),
			slog.Any("err", err))
		var rejected *chunkStatusError
		switch {
		case errors.Is(err, errPeerGone), errors.Is(err, errChunkWaitAborted), errors.Is(err, errNotNow):
			// The peer did not answer, the bridge stopped while an answer was
			// awaited, or nothing can be established now. Each further record
			// would fail alike, or wait its retransmissions out; this one and
			// they stay former.
			return ok, err
		case errors.As(err, &rejected) && rejected.status == contract.StatusInvalidSubscription:
			// The peer refused this one as unknown: its older ones are not
			// tried.
			f.drop(p, func(uint32) bool { return true })
			return ok, nil
		}
		f.drop(p, func(id uint32) bool { return id == rec.SubscriptionID })
	}
	return ok, nil
}

// chunkStatusError is a priming-report chunk the peer answered with an
// error status.
type chunkStatusError struct{ status contract.Status }

func (e *chunkStatusError) Error() string {
	return "bridge: peer answered priming report with " + e.status.String()
}

// establishFormerSubscription re-creates rec on the peer's session and
// sends its priming report. Mirrors matter.js
// InteractionServer.establishFormerSubscription: a ServerSubscription with
// the old id and the stored intervals, `sendInitialReport(..., true)` on a
// device-initiated exchange — status reports suppressed, no
// SubscribeResponse — then `activate()`, which is when SubscriptionsServer
// records it again.
func (b *Bridge) establishFormerSubscription(ctx context.Context, rec subscription.PeerSubscription, link peerLink) error {
	m := b.subscriptionManagerLocked()
	// The re-established subscription's priming report is one request.
	dispatcher := b.requestDispatcher()
	if m == nil || dispatcher == nil {
		return fmt.Errorf("%w: no subscription manager or dispatcher", errNotNow)
	}
	d, ok := b.describeSession(link.sessionID)
	if !ok {
		// The lookup does not describe the session the subscription would
		// move onto: it has no subject, so nothing is established on it
		// (as [Bridge.supersedingSubjectMatches] refuses it). It ended since
		// the connect.
		return fmt.Errorf("%w: the session to it is not described", errPeerGone)
	}
	if d.AuthMode != datatype.AuthModeCASE || d.Fabric != rec.FabricIndex || d.PeerNodeID != rec.PeerNodeID {
		// A session of another subject than the record's.
		return errors.New("bridge: re-establishment session is not the subscriber's")
	}

	// A record written before a subscription's paths were cleared of
	// this node's id restores as Subscribe admits one: a path naming this
	// node names none, a path naming another node is left out (as
	// handleSubscribeRequest). The priming report reads the same paths.
	localNodeID := d.localNodeID()
	rec.AttributeRequests = pathsForThisNode(rec.AttributeRequests, localNodeID)
	rec.EventRequests = im.EventPathsForNode(rec.EventRequests, localNodeID)
	target := subTarget{
		src:       link.addr,
		sessionID: link.sessionID,
		// A persisted subscription is a CASE peer's
		// ([Bridge.persistSubscription] keeps no PASE one).
		subject: contract.Subject{
			AuthMode:       datatype.AuthModeCASE,
			Fabric:         d.Fabric,
			NodeID:         d.PeerNodeID,
			CATs:           d.PeerCATs,
			LocalNodeID:    localNodeID,
			FabricFiltered: rec.IsFabricFiltered,
		},
	}
	sub, err := m.Restore(rec, link.sessionID, b.newReportState(m, target))
	if errors.Is(err, subscription.ErrFabricQuotaExceeded) || errors.Is(err, subscription.ErrNoReportSender) {
		return fmt.Errorf("%w: %w", errNotNow, err)
	}
	if err != nil {
		return err
	}
	b.recordSubscriptionsActive(ctx, m)
	if sub.IsClosed() {
		return fmt.Errorf("%w: former subscription %d closed meanwhile", errPeerGone, sub.ID)
	}

	subject, ok := b.reportSubject(target)
	if !ok {
		_ = m.Release(sub.ID)
		return fmt.Errorf("%w: the session of former subscription %d ended meanwhile", errPeerGone, sub.ID)
	}
	// The read lives as long as the bridge, the session and the
	// subscription, not as long as ctx ([Bridge.sendPrimingReport]).
	readCtx, run := b.beginRead(context.WithoutCancel(ctx), subject, target.sessionID)
	defer run.end()
	run.endsWith(b.handlerContext()) //nolint:contextcheck // an end of the read beside its ctx
	if st := reportStateOf(sub); st != nil {
		run.endsWith(st.life) //nolint:contextcheck // an end of the read beside its ctx
	}
	readCtx = withReadAuthority(readCtx, dispatcher)
	primingReq := im.SubscribeRequest{
		MinIntervalFloor:   rec.MinIntervalFloor,
		MaxIntervalCeiling: rec.MaxIntervalCeiling,
		AttributeRequests:  rec.AttributeRequests,
		EventRequests:      rec.EventRequests,
		FabricFiltered:     rec.IsFabricFiltered,
	}
	if !b.primingMatches(readCtx, dispatcher, primingReq) {
		// matter.js #processAttributesAndEventsReport: "Subscription
		// failed because no attributes or events are matching the query".
		_ = m.Release(sub.ID)
		return &chunkStatusError{status: contract.StatusInvalidAction}
	}
	// The report is generated chunk by chunk, as a Subscribe's priming
	// report. `suppressStatusReports`: re-establishment simulates a
	// subscription that never went away, so per-path errors are not
	// reported again — the event paths' as the attribute paths'.
	attributes := b.newPrimingSource(readCtx, dispatcher, primingReq)
	attributes.suppressStatuses = true
	var report im.ReportData
	var events func() []im.EventReport
	if len(primingReq.EventRequests) > 0 {
		events = func() []im.EventReport {
			report.EventReports = b.primingEvents(readCtx, dispatcher, primingReq, attributes.suppressStatuses)
			return report.EventReports
		}
	}
	limits := b.chunkLimitsFor(target.src, target.sessionID)
	chunker := newReportChunker(b.logger, im.ReportData{HasSubscription: true, SubscriptionID: sub.ID}, limits.budget, limits.hardCap, attributes.next, events).ForRead(readCtx, run.pass)
	if err := b.sendPrimingReport(reportSend{subTarget: target, exchangeID: b.nextOutboundExchangeID()}, chunker); err != nil {
		_ = m.Release(sub.ID)
		return err
	}
	// The priming ends as a SubscribeRequest's does (sendSubscribeResponse):
	// the events the report carried are not owed again, and the engine
	// reports from now on.
	if latest, ok := latestEventNumber(report.EventReports); ok {
		sub.PrimedEvents(latest)
	}
	// Before its reports begin: they may make it a former one again.
	b.resumption.former.forget(sub.ID)
	b.activateSubscription(sub, b.clk().Now())
	b.signalSubscriptionEstablished(sub.ID, rec.MaxIntervalCeiling, "reestablished")
	b.logger.InfoContext(ctx, "matter.subscription.reestablished_one",
		slog.Int("subscription_id", int(sub.ID)),
		slog.Int("session_id", int(link.sessionID)),
		slog.Int("max_interval", int(sub.MaxIntervalCeiling)),
		slog.Duration("send_interval", sub.SendInterval()))
	b.persistSubscription(ctx)
	return nil
}

// sendPrimingReport streams the chunks chunker generates on target's
// exchange, one at a time — the next generated only once the peer
// answered the last — waiting for the peer's IM StatusResponse to each — matter.js
// InteractionMessenger.sendDataReport with its default waitForAck. Each
// chunk piggybacks the acknowledgement the bridge owes on the exchange.
// A send that fails, a chunk left unanswered and a wait the session's
// close disarmed are [errPeerGone]; an error status is a
// [chunkStatusError]. The wait lives as long as the bridge: it ends with
// [errChunkWaitAborted] when the bridge's handler context ends — Stop
// cancels it — and not with the context the re-establishment was called
// under, which a host may bound to its start-up (node.Start derives the
// node's lifetime from its ctx WithoutCancel).
func (b *Bridge) sendPrimingReport(target reportSend, chunker *reportChunker) error {
	leg := chunkLeg{
		op: "subscribe.reestablish", src: target.src,
		exchange: reportExchangeKey(target.sessionID, target.exchangeID),
		send: func(_ int, body []byte) (datatype.MessageCounter, error) {
			chunkTarget := target
			if counter, ok := b.takeOwedAck(reportExchangeKey(target.sessionID, target.exchangeID)); ok {
				chunkTarget.hasAck, chunkTarget.ackCounter = true, counter
			}
			return b.sendUnsolicitedIM(chunkTarget, im.OpcodeReportData, body)
		},
		done: b.handlerContext().Done(),
	}
	first, have, err := chunker.Next()
	n := 0
	if err == nil && have {
		n, err = b.streamChunks(leg, first, chunker)
	}
	var rejected *chunkRejectedError
	switch {
	case errors.As(err, &rejected):
		return &chunkStatusError{status: rejected.status}
	case errors.Is(err, errChunkUnsent), errors.Is(err, errChunkUnanswered), errors.Is(err, errChunkWaitDisarmed):
		return fmt.Errorf("%w: chunk %d: %w", errPeerGone, n, err)
	}
	return err
}
