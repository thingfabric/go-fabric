// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"sync"
	"time"
)

// reporter is the per-subscription report state, a state component of
// the Bridge (ADR 0005, amendment of 2026-12-11): what an ongoing report
// owes its subscription, its exchange, its send-error count, the
// subject's access state, the event-emit lock and the routing target of
// every live subscription. Its fields are touched only in the files
// TestBridgeComponentStateIsPrivate lists for it — the report path of
// subscribe.go and supersession.go until they are split — and elsewhere
// through its methods. Its locks are leaves: nothing of the Bridge and
// no port is called while one is held, except the subscription fan-out
// that emitMu serialises by design ([Bridge.EmitEvent]).
type reporter struct {
	// counterOwner maps the outbound-reliable MessageCounter of an
	// ongoing report's last message ([reportCounterKey]) to what the
	// report owes its subscription, while its reporter waits for the
	// peer's StatusResponse ([Bridge.deliverOngoingReport]). The peer's
	// acknowledgement drops it ([Bridge.releaseReportCounter]); the ACK
	// pump's [mrp.ErrMaxRetransmissionsReached] takes it as a failed
	// update and ends the wait ([Bridge.noteReportUndelivered]).
	counterOwner sync.Map // map[uint64]*owedReport

	// sendErrorCount tracks how many consecutive send failures the
	// ongoing report path has accumulated per subscription. matter.js's
	// ServerSubscription.ts retries an ongoing report up to 2 times
	// before cancelling; this counter implements the same back-off so
	// a transient send error (e.g. a momentary socket-write hiccup or
	// fabric reload race) does not immediately reap an otherwise-healthy
	// subscription. Reset by a delivered update: a report the peer
	// answered with a Success StatusResponse. Subs that never reach 0
	// again — peer truly gone — exceed the cap and get closed via the
	// existing eviction path.
	sendErrorCount sync.Map // map[uint32]int  (subscriptionID → consecutive failures)
	// quietTerminations names the subscriptions a refused flush report is
	// terminating at this moment ([Bridge.closeRefusedFlush]): their
	// terminated hook forgets the persisted record but starts no
	// re-announce.
	quietTerminations sync.Map // map[uint32]struct{}
	// updateMu guards every change of sendErrorCount
	// ([Bridge.noteSubscriptionSendError], [Bridge.resetFailedUpdates]):
	// the reporter, the ACK pump and a subscription's release change a
	// subscription's count from their own goroutines. A leaf lock:
	// nothing is called while it is held.
	updateMu sync.Mutex

	// access remembers, per subscription, what [Bridge.subjectReadsNothing]
	// last found: the ACL and topology the subject last read a path
	// under, and the ACL and topology of a first refusing observation.
	access sync.Map // map[uint32]*subjectAccess (subscriptionID → state)

	// emitMu makes an event's append and its subscription fan-out one
	// step ([Bridge.EmitEvent]), so subscriptions learn of events in
	// number order: a subscription keeps only the lowest number it owes
	// and reads the rest from the Bridge's eventLog when its report is
	// due.
	emitMu sync.Mutex

	// exchangeOwner maps the bridge-initiated exchange an ongoing
	// subscription report currently rides ([mrp.ExchangeKey] with
	// Initiator=true, the bridge's role) to the owning subscription ID,
	// so the peer's IM StatusResponse on that exchange can be attributed
	// back to the subscription. subExchange is the reverse map
	// (subID → key) that keeps the table at one entry per live
	// subscription: a new report replaces the previous exchange, and
	// every reap path drops both halves. matter.js keeps the same
	// association as ServerSubscription.#currentSendExchange.
	//
	// map[mrp.ExchangeKey]uint32 / map[uint32]mrp.ExchangeKey
	exchangeOwner sync.Map
	subExchange   sync.Map

	// chunkTimeoutOverride pins the per-chunk
	// StatusResponse wait bound ([Bridge.chunkStatusResponseTimeout])
	// for tests that must not sit through the derived MRP worst case;
	// zero (production) derives it.
	chunkTimeoutOverride time.Duration

	// targets maps an active subscription ID to the routing
	// metadata the ongoing-report pump needs to ship a fresh
	// ReportData back to the commissioner: the original UDP src, the
	// peer's SourceNodeID (echoed as DestNodeID per §4.4.1.2), the
	// exchange ID, and the operational session ID. Populated by
	// handleSubscribeRequest after a successful Subscribe; consumed by
	// [Bridge.reportSubscription] from the manager's reporter
	// callback.
	//
	// map[uint32]subTarget
	targets sync.Map
}

// loadTarget returns the routing target stored for subscription subID
// (a subTarget).
func (r *reporter) loadTarget(subID uint32) (any, bool) { return r.targets.Load(subID) }

// storeTarget records the routing target of subscription subID.
func (r *reporter) storeTarget(subID uint32, t subTarget) { r.targets.Store(subID, t) }

// rangeTargets calls f for every live subscription's ID and routing
// target until f returns false.
func (r *reporter) rangeTargets(f func(subID, target any) bool) { r.targets.Range(f) }
