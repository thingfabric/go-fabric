// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"net"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// reportState is what the bridge keeps of one subscription's reports: where
// they go, the report under way, the failed updates in a row and what the ACL
// walk last found. The subscription manager holds it with the subscription
// ([subscription.State]) from the admission to the end, so a report, a peer's
// answer or a session's change that comes after the end finds it ended, and
// nothing is left to release.
//
// matter.js keeps the same as fields of its ServerSubscription
// (packages/node/src/node/server/ServerSubscription.ts:129-162 at effbe2151).
type reportState struct {
	b *Bridge
	// m is the manager that admitted the subscription.
	m *subscription.Manager
	// life ends with the subscription: a report waiting on its peer stops
	// ([reportState.abort]).
	life    context.Context //nolint:containedctx // the subscription's own, not a call's
	endLife context.CancelFunc
	// access is the ACL walk's ([Bridge.subjectReadsNothing]); it has a lock of
	// its own, held over the walk's reads.
	access subjectAccess

	// mu guards the fields below. Under it only the reporter's exchange index
	// and the session routes are asked, whose locks are leaves; no port is
	// called.
	mu     sync.Mutex
	target subTarget
	// failed counts the failed updates in a row
	// ([Bridge.noteSubscriptionSendError]).
	failed int
	// exchange is the one the last report rode, once there was one: the peer's
	// error status there ends the subscription, also after the reporter
	// stopped waiting ([Bridge.closeSubscriptionByExchange]).
	exchange    mrp.ExchangeKey
	hasExchange bool
	sub         *subscription.Subscription // the one at exchange
	// underWay is the report whose last message the ACK pump retransmits, until
	// it is acknowledged or settled ([Bridge.noteReportUndelivered]).
	underWay *owedReport
	// ended is set by whoever ends the subscription first, before the manager
	// closes it: from then on nothing is reported and nothing counted.
	ended bool
	// quiet is the end of a refused flush ([Bridge.closeRefusedFlush]).
	quiet bool
}

// newReportState is the state of a subscription m is about to admit, whose
// reports go to target.
func (b *Bridge) newReportState(m *subscription.Manager, target subTarget) *reportState {
	life, end := context.WithCancel(context.Background())
	return &reportState{b: b, m: m, life: life, endLife: end, target: target}
}

// reportStateOf is sub's state, nil when the bridge did not admit it.
func reportStateOf(sub *subscription.Subscription) *reportState {
	if sub == nil {
		return nil
	}
	st, _ := sub.State.(*reportState)
	return st
}

// subscribeTarget is the target of the subscription a SubscribeRequest asks
// for. subject is the one the request was judged by: the ongoing reports are
// authorised against the exact identity that opened the subscription.
func subscribeTarget(src net.Addr, requestHdr *message.Header, subject contract.Subject) subTarget {
	subject.LargeMessage = false // each report's route says it ([Bridge.reportSubject])
	return subTarget{
		src:                 src,
		hasPeerSourceNodeID: requestHdr.HasSourceNodeID,
		peerSourceNodeID:    datatype.NodeID(requestHdr.SourceNodeID),
		sessionID:           requestHdr.SessionID,
		subject:             subject,
	}
}

// current is the target reports go to now; ok is false once the subscription
// ended, or when it has no route.
func (s *reportState) current() (target subTarget, ok bool) {
	target, ok = s.live()
	return target, ok && !isNilRoute(target.src)
}

// live is the target, routed or not; ok is false once the subscription ended.
func (s *reportState) live() (target subTarget, ok bool) {
	if s == nil {
		return subTarget{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.target, !s.ended
}

// follow re-points the reports at the session sub reports on now, when it
// differs, and starts the count of failed updates again; it reports whether it
// did. The session is read under the state's lock: of two supersessions at once
// the one that follows last finds the last session, not the one it moved sub
// onto. The count starts at zero because it measures one session's
// reachability (matter.js
// packages/node/src/node/server/ServerSubscription.ts:830-831 at effbe2151).
func (s *reportState) follow(sub *subscription.Subscription) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sessionID := sub.CurrentSessionID()
	if s.ended || s.target.sessionID == sessionID {
		return false
	}
	s.target = s.b.supersededTarget(s.target, sessionID)
	s.failed = 0
	return true
}

// left reports whether the reports have moved off sessionID, the session one of
// them went out on, since it was sent: a failure there says nothing about the
// session the subscription reports on now. Mirrors matter.js
// packages/node/src/node/server/ServerSubscription.ts:569-577 at effbe2151
// (sentOn !== this.session).
func (s *reportState) left(sessionID datatype.SessionID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.ended && s.target.sessionID != sessionID
}

// failedUpdate counts one failed update and returns the count, 0 for a
// subscription that ended: nothing is left to count against. The one that
// exceeds [sendErrorRetryLimit] ends the subscription (last), in the same step,
// so a failure taken at the same moment finds it ended.
func (s *reportState) failedUpdate() (count int, last bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return 0, false
	}
	s.failed++
	if s.failed > sendErrorRetryLimit {
		s.endLocked()
		return s.failed, true
	}
	return s.failed, false
}

// delivered starts the count of failed updates again.
func (s *reportState) delivered() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = 0
}

// rides records that sub's last report rides exchange, in place of the one
// before; owed is what it owes while its last message is retransmitted, nil for
// a report nothing retransmits.
func (s *reportState) rides(sub *subscription.Subscription, exchange mrp.ExchangeKey, owed *owedReport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.leaveExchangeLocked()
	s.b.reports.exchanges.put(exchange, sub)
	s.exchange, s.hasExchange, s.sub, s.underWay = exchange, true, sub, owed
}

// undelivered takes the report whose last message was counter, if it is still
// under way.
func (s *reportState) undelivered(counter datatype.MessageCounter) *owedReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	owed := s.underWay
	if owed == nil || owed.counter != counter {
		return nil
	}
	s.underWay = nil
	return owed
}

// settledReport forgets owed, whose reporter stopped waiting.
func (s *reportState) settledReport(owed *owedReport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.underWay == owed {
		s.underWay = nil
	}
}

// end ends the reports ahead of the subscription's close and reports whether
// they had not ended yet.
func (s *reportState) end(quiet bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return false
	}
	s.quiet = quiet
	s.endLocked()
	return true
}

// endLocked is end's work; the caller holds mu.
func (s *reportState) endLocked() {
	s.ended = true
	s.leaveExchangeLocked()
	s.underWay = nil
}

// leaveExchangeLocked takes the last report's exchange from the index; the
// caller holds mu.
func (s *reportState) leaveExchangeLocked() {
	if s.hasExchange {
		s.b.reports.exchanges.drop(s.exchange, s.sub)
		s.hasExchange, s.sub = false, nil
	}
}

// Ended implements [subscription.State]: the one place a subscription's end is
// told from. The session-teardown path carries a termination's "reconnect"
// broadcast, so a stopping bridge starts none, and a fabric being removed has
// no announced service left and starts none either; a refused flush starts none
// ([Bridge.closeRefusedFlush]).
//
// Mirrors matter.js at effbe2151: a terminated subscription is forgotten, one
// closed with its session stays recorded for the re-establishment after a
// restart (SubscriptionsServer.ts:168-187), and a terminated one's fabric is
// advertised again (packages/protocol/src/protocol/DeviceAdvertiser.ts:174-179:
// #advertiseFabric(session.fabric, "reconnect"), whose Advertiser.advertise
// starts the fabric's advertisement, Advertiser.ts:32-43, without resetting a
// running schedule, Advertisement.ts:78-91).
func (s *reportState) Ended(sub *subscription.Subscription, terminated bool) {
	cause := ""
	if terminated {
		cause = "terminated"
	}
	s.b.signalSubscription(pairsignal.SubscriptionClosed, sub.ID, cause, 0)
	s.end(false)
	s.endLife()
	s.b.recordSubscriptionsActive(s.b.runValues(), s.m)
	if !terminated {
		return
	}
	s.b.forgetPersistedSubscription(sub.ID)
	if !s.quiet {
		s.b.triggerSessionReannounce(sub.FabricIndex)
	}
}

// endSubscription ends sub for good because of cause, unless it ended already,
// and reports whether it did. The reports end first, so none starts while the
// manager closes the subscription.
func (b *Bridge) endSubscription(sub *subscription.Subscription, cause string, quiet bool) bool {
	st := reportStateOf(sub)
	if st == nil || !st.end(quiet) {
		return false
	}
	st.close(sub, cause, 0)
	return true
}

// close names the cause of an end the reports have taken already and closes the
// subscription.
func (s *reportState) close(sub *subscription.Subscription, cause string, failures int) {
	s.b.signalSubscription(pairsignal.SubscriptionEnding, sub.ID, cause, failures)
	if s.m != nil {
		_ = s.m.Close(sub.ID) // ErrNotFound is fine: closed by the peer or the manager at the same moment
	}
}

// reportExchanges finds the subscription whose last report rides an exchange
// this node opened: the peer's answer and the ACK pump name nothing else.
type reportExchanges struct {
	mu   sync.Mutex
	subs map[mrp.ExchangeKey]*subscription.Subscription
}

// put records that sub's last report rides key.
func (x *reportExchanges) put(key mrp.ExchangeKey, sub *subscription.Subscription) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.subs == nil {
		x.subs = make(map[mrp.ExchangeKey]*subscription.Subscription)
	}
	x.subs[key] = sub
}

// drop removes key while it is sub's: the 16 bits of an exchange id come round,
// and another subscription's report may ride the same key by now.
func (x *reportExchanges) drop(key mrp.ExchangeKey, sub *subscription.Subscription) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.subs[key] == sub {
		delete(x.subs, key)
	}
}

// on returns the subscription whose last report rides exchangeID on sessionID,
// nil for none.
func (x *reportExchanges) on(sessionID datatype.SessionID, exchangeID datatype.ExchangeID) *subscription.Subscription {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.subs[reportExchangeKey(sessionID, exchangeID)]
}

// onSession returns the subscriptions whose last report rides an exchange of
// sessionID.
func (x *reportExchanges) onSession(sessionID datatype.SessionID) (subs []*subscription.Subscription) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for key, sub := range x.subs {
		if key.SessionID == sessionID {
			subs = append(subs, sub)
		}
	}
	return subs
}

// reportExchangeKey is the key of an exchange this node opened for a report.
func reportExchangeKey(sessionID datatype.SessionID, exchangeID datatype.ExchangeID) mrp.ExchangeKey {
	return mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: true}
}
