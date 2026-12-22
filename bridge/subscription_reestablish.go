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

// peerBlockList is matter.js reestablishFormerSubscriptions' `peerStopList`:
// peers whose former subscriptions must not be (further) re-established —
// because the peer already began a normal subscribe, or because reaching
// it failed.
type peerBlockList struct {
	// mu guards peers.
	mu    sync.Mutex
	peers map[peerKey]struct{}
}

func (l *peerBlockList) add(k peerKey) {
	l.mu.Lock()
	l.peers[k] = struct{}{}
	l.mu.Unlock()
}

func (l *peerBlockList) has(k peerKey) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.peers[k]
	return ok
}

// noteSubscriptionEstablishmentStarted is the Go form of matter.js
// InteractionServer.subscriptionEstablishmentStarted: a normal subscribe
// from the peer has begun, so a re-establishment still running leaves the
// peer alone.
func (b *Bridge) noteSubscriptionEstablishmentStarted(fabricIndex datatype.FabricIndex, nodeID datatype.NodeID) {
	b.resumption.mu.Lock()
	block := b.resumption.block
	b.resumption.mu.Unlock()
	if block != nil && nodeID != 0 {
		block.add(peerKey{fabricIndex: fabricIndex, nodeID: nodeID})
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

// ReestablishFormerSubscriptions re-establishes the subscriptions of the
// previous run, loaded at [Bridge.Start], towards the controllers that
// held them. For each peer it obtains a CASE session — opening one as the
// initiator, within [subscription.ReestablishTimeout] — then re-creates
// each subscription under its old id and sends its priming report on a
// fresh exchange, without a SubscribeResponse: the controller still
// believes the subscription exists.
//
// Mirrors matter.js SubscriptionsServer.reestablishFormerSubscriptions
// (packages/node/src/behavior/system/subscriptions/SubscriptionsServer.ts):
// peers are handled in parallel, a peer that begins a normal subscribe
// meanwhile is skipped, a peer that cannot be reached is skipped
// entirely, a peer's subscriptions are tried newest first and its loop
// stops at a transport failure or an InvalidSubscription answer; the
// store is put back into creation order afterwards. A subscription that does not come back is
// not recorded again — it is dropped. The former set is consumed: a
// second call does nothing.
//
// A host calls it once its CASE identities are loaded and before it
// announces its operational records; matter.js runs it in
// CommissioningServer before enterOperationalMode. Nothing here fails the
// bridge; every failure costs only that peer's re-establishment.
func (b *Bridge) ReestablishFormerSubscriptions(ctx context.Context) ReestablishResult {
	b.resumption.mu.Lock()
	if b.resumption.disabled {
		b.resumption.mu.Unlock()
		return ReestablishResult{}
	}
	former := b.resumption.former
	b.resumption.former = nil
	if len(former) == 0 {
		b.resumption.mu.Unlock()
		b.logger.DebugContext(ctx, "matter.subscription.reestablish.none")
		return ReestablishResult{}
	}
	block := &peerBlockList{peers: make(map[peerKey]struct{})}
	b.resumption.block = block
	b.resumption.mu.Unlock()
	defer func() {
		b.resumption.mu.Lock()
		if b.resumption.block == block {
			b.resumption.block = nil
		}
		b.resumption.mu.Unlock()
	}()

	// Group by peer, keeping each peer's persisted order.
	var order []peerKey
	byPeer := make(map[peerKey][]subscription.PeerSubscription)
	for _, rec := range former {
		k := peerKey{fabricIndex: rec.FabricIndex, nodeID: rec.PeerNodeID}
		if _, seen := byPeer[k]; !seen {
			order = append(order, k)
		}
		byPeer[k] = append(byPeer[k], rec)
	}

	var (
		// mu guards done, which the per-peer goroutines append their
		// re-established ids to.
		mu   sync.Mutex
		done []uint32
		wg   sync.WaitGroup
	)
	for _, k := range order {
		wg.Go(func() {
			ids := b.reestablishPeer(ctx, k, byPeer[k], block)
			mu.Lock()
			done = append(done, ids...)
			mu.Unlock()
		})
	}
	wg.Wait()
	b.restoreCreationOrder(ctx, former)

	idStrs := make([]string, 0, len(done))
	for _, id := range done {
		idStrs = append(idStrs, strconv.FormatUint(uint64(id), 10))
	}
	b.logger.InfoContext(ctx, "matter.subscription.reestablished",
		slog.Int("reestablished", len(done)),
		slog.Int("former", len(former)),
		slog.String("ids", strings.Join(idStrs, ",")))
	return ReestablishResult{Former: len(former), Reestablished: done}
}

// reestablishPeer runs one peer's share of ReestablishFormerSubscriptions.
func (b *Bridge) reestablishPeer(ctx context.Context, k peerKey, recs []subscription.PeerSubscription, block *peerBlockList) []uint32 {
	if block.has(k) {
		b.logger.DebugContext(ctx, "matter.subscription.reestablish.skip_peer",
			slog.Int("fabric_index", int(k.fabricIndex)), slog.Uint64("node_id", uint64(k.nodeID)))
		return nil
	}
	connCtx, cancel := clock.WithTimeout(ctx, b.clk(), subscription.ReestablishTimeout)
	link, err := b.connectPeer(connCtx, k.fabricIndex, k.nodeID)
	cancel()
	if err != nil {
		block.add(k)
		b.logger.DebugContext(ctx, "matter.subscription.reestablish.connect_failed",
			slog.Int("fabric_index", int(k.fabricIndex)), slog.Uint64("node_id", uint64(k.nodeID)),
			slog.Any("err", err))
		return nil
	}

	var ok []uint32
	// Newest first: an older record is likelier the one the peer dropped,
	// and InvalidSubscription ends this peer's loop. recs is in the
	// store's order, least recently saved first. Mirrors matter.js
	// SubscriptionsServer.ts:323-325 at effbe2151
	// (`peerSubscriptions.reverse()`); review II, R2-P2-sess-01.
	for _, rec := range slices.Backward(recs) {
		if block.has(k) {
			b.logger.DebugContext(ctx, "matter.subscription.reestablish.skip",
				slog.Int("subscription_id", int(rec.SubscriptionID)))
			continue
		}
		// A stopped bridge sends no first chunk of another record: the
		// re-establishment lives as long as the bridge (its handler
		// context, which Stop cancels), not as long as ctx.
		if b.handlerContext().Err() != nil {
			return ok
		}
		err := b.establishFormerSubscription(ctx, rec, link)
		if err == nil {
			ok = append(ok, rec.SubscriptionID)
			continue
		}
		b.logger.DebugContext(ctx, "matter.subscription.reestablish.failed",
			slog.Int("subscription_id", int(rec.SubscriptionID)),
			slog.Uint64("node_id", uint64(k.nodeID)),
			slog.Any("err", err))
		var rejected *chunkStatusError
		switch {
		case errors.Is(err, errPeerGone):
			// Report sends do not declare peer loss, so nothing else would
			// stop this loop from spending a full MRP window on each of the
			// peer's remaining subscriptions.
			return ok
		case errors.Is(err, errChunkWaitAborted):
			// The bridge stopped while a chunk's answer was awaited.
			return ok
		case errors.As(err, &rejected) && rejected.status == contract.StatusInvalidSubscription:
			// The peer dropped its state for us; another of its
			// subscriptions surviving is too unlikely to spend a priming
			// report finding out.
			return ok
		}
	}
	return ok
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
	// The re-established subscription's priming report is one request
	// (review E17, finding 138).
	dispatcher := b.requestDispatcher()
	if m == nil || dispatcher == nil {
		return errors.New("bridge: no subscription manager or dispatcher")
	}
	d, ok := b.describeSession(link.sessionID)
	if !ok {
		// The lookup does not describe the session the subscription would
		// move onto: it has no subject, so nothing is established on it
		// (as [Bridge.supersedingSubjectMatches] refuses it).
		return errors.New("bridge: re-establishment session not described")
	}
	subjectNodeID, subjectCATs := d.PeerNodeID, d.PeerCATs
	if subjectNodeID == 0 {
		subjectNodeID = rec.PeerNodeID
	}
	fabricIndex := d.Fabric
	if fabricIndex == 0 {
		fabricIndex = rec.FabricIndex
	}

	// A record written before a subscription's paths were cleared of
	// this node's id restores as Subscribe admits one: a path naming this
	// node names none, a path naming another node is left out (review
	// II, R2-P6-store-0506, N4-im2-2; as handleSubscribeRequest,
	// R2-P2-alloc-07, R2-P4-imread-07). The priming report reads the
	// same paths.
	d.Fabric = fabricIndex
	localNodeID := d.localNodeID()
	rec.AttributeRequests = pathsForThisNode(rec.AttributeRequests, localNodeID)
	rec.EventRequests = im.EventPathsForNode(rec.EventRequests, localNodeID)
	sub, err := m.Restore(rec, link.sessionID)
	if err != nil {
		return err
	}
	b.recordSubscriptionsActive(ctx, m)
	target := subTarget{
		src:           link.addr,
		sessionID:     link.sessionID,
		exchangeID:    b.nextOutboundExchangeID(),
		peerInitiator: false, // this node opens the exchange
		// A persisted subscription is a CASE peer's
		// ([Bridge.persistSubscription] keeps no PASE one).
		subject: contract.Subject{
			AuthMode:       datatype.AuthModeCASE,
			Fabric:         fabricIndex,
			NodeID:         subjectNodeID,
			CATs:           subjectCATs,
			LocalNodeID:    localNodeID,
			FabricFiltered: rec.IsFabricFiltered,
		},
	}
	b.reports.storeTarget(sub.ID, target)
	// A newer session that superseded link's while the route was stored
	// has the subscription already ([Bridge.SessionSuperseded]).
	b.followMovedSession(m, sub.ID)
	if b.releaseTargetOfClosed(m, sub.ID) {
		return fmt.Errorf("bridge: former subscription %d closed while it was re-established", sub.ID)
	}

	readCtx := withReadAuthority(contract.WithSubject(ctx, b.reportSubject(target)), dispatcher)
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
	// report (review II, decision 44). `suppressStatusReports`:
	// re-establishment simulates a subscription that never went away, so
	// per-path errors are not reported again — the event paths' as the
	// attribute paths' (R2-P6-wire-0510).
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
	chunker := newReportChunker(b.logger, im.ReportData{HasSubscription: true, SubscriptionID: sub.ID}, limits.budget, limits.hardCap, attributes.next, events)
	if err := b.sendPrimingReport(target, chunker); err != nil {
		_ = m.Release(sub.ID)
		return err
	}
	// The priming ends as a SubscribeRequest's does (sendSubscribeResponse):
	// the events the report carried are not owed again, and the engine
	// reports from now on (review II, R2-P1-dr-req-06).
	if latest, ok := latestEventNumber(report.EventReports); ok {
		sub.PrimedEvents(latest)
	}
	b.activateSubscription(sub, b.clk().Now())
	b.signalSubscriptionEstablished(sub.ID, rec.MaxIntervalCeiling, "reestablished")
	b.logger.InfoContext(ctx, "matter.subscription.reestablished_one",
		slog.Int("subscription_id", int(sub.ID)),
		slog.Int("session_id", int(link.sessionID)),
		slog.Int("max_interval", int(sub.MaxIntervalCeiling)),
		slog.Duration("send_interval", sub.SendInterval()))
	b.persistSubscription(ctx, sub.ID)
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
func (b *Bridge) sendPrimingReport(target subTarget, chunker *reportChunker) error {
	leg := chunkLeg{
		op: "subscribe.reestablish", src: target.src,
		sessionID: target.sessionID, exchangeID: target.exchangeID, role: true,
		send: func(_ int, body []byte) (datatype.MessageCounter, error) {
			chunkTarget := target
			if counter, ok := b.takeOwedAck(target.sessionID, target.exchangeID, true); ok {
				chunkTarget.hasAck, chunkTarget.ackCounter = true, counter
			}
			return b.sendUnsolicitedIM(chunkTarget, im.OpcodeReportData, body)
		},
		done: b.handlerContext().Done(),
	}
	chunk, have, err := chunker.Next()
	if err != nil {
		return err
	}
	for i := 0; have; i++ {
		body, err := EncodeReportData(chunk)
		if err != nil {
			return err
		}
		res, err := b.sendChunk(leg, i, body, chunk, chunkWaitHere)
		var rejected *chunkRejectedError
		switch {
		case err == nil:
		case !res.sent:
			return fmt.Errorf("%w: %w", errPeerGone, err)
		case errors.As(err, &rejected):
			return &chunkStatusError{status: rejected.status}
		case errors.Is(err, errChunkUnanswered), errors.Is(err, errChunkWaitDisarmed):
			return fmt.Errorf("%w: chunk %d: %w", errPeerGone, i, err)
		default:
			return err
		}
		if chunk, have, err = chunker.Next(); err != nil {
			return err
		}
	}
	return nil
}
