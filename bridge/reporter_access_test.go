// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Test access to the reporter component's state and to a subscription's
// [reportState]: the only test file that may touch the component's fields
// (TestBridgeComponentStateIsPrivate).

// subscriptionByID is the subscription id of b's manager, nil for none.
func (b *Bridge) subscriptionByID(id uint32) *subscription.Subscription {
	if m := b.subscriptionManagerLocked(); m != nil {
		if sub, err := m.Get(id); err == nil {
			return sub
		}
	}
	return nil
}

// plantTarget routes the reports of subscription id to target. A subscription
// the manager does not hold is admitted under that id, priming, on a manager
// attached for it when there is none; one a test admitted without the bridge is
// given its state here, before anything reports on it.
//
// The session a test does not describe is described as the target's subscriber's,
// a PASE one where the test names none.
func (b *Bridge) plantTarget(id uint32, target subTarget) *subscription.Subscription {
	if target.subject.AuthMode == 0 {
		target.subject.AuthMode = datatype.AuthModePASE
	}
	b.describePlanted(target)
	m := b.subscriptionManagerLocked()
	if m == nil {
		m = subscription.NewManager(subscription.Config{MaxSubscriptionsPerFabric: 100}, nil)
		if err := b.AttachSubscriptionManager(m); err != nil {
			panic(err)
		}
	}
	sub, err := m.Get(id)
	if err != nil {
		sub, err = m.Restore(subscription.PeerSubscription{
			SubscriptionID: id, FabricIndex: target.subject.Fabric, PeerNodeID: target.subject.NodeID,
			AttributeRequests: []im.ConcreteAttributePath{{}}, MaxInterval: 60,
		}, target.sessionID, b.newReportState(m, target))
		if err != nil {
			panic(err)
		}
		return sub
	}
	st := reportStateOf(sub)
	if st == nil {
		sub.State = b.newReportState(m, target)
		return sub
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.target = target
	return sub
}

// plantedSessions describes the sessions of planted targets beside a lookup that
// does not.
type plantedSessions struct {
	SessionLookup
	planted *sync.Map // datatype.SessionID → SessionDescriptor
}

func (p plantedSessions) DescriptorFor(id datatype.SessionID) (SessionDescriptor, bool) {
	if d, ok := describeSessionWith(p.SessionLookup, id); ok {
		return d, true
	}
	d, _ := p.planted.Load(id)
	described, ok := d.(SessionDescriptor)
	return described, ok
}

// describePlanted describes target's session as its subscriber's when the bridge
// does not know it.
func (b *Bridge) describePlanted(target subTarget) {
	if _, ok := b.describeSession(target.sessionID); ok {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	sessions, ok := b.sessions.(plantedSessions)
	if !ok {
		sessions = plantedSessions{b.sessions, &sync.Map{}}
		b.sessions = sessions
	}
	s := target.subject
	sessions.planted.Store(target.sessionID, SessionDescriptor{AuthMode: s.AuthMode, Fabric: s.Fabric, PeerNodeID: s.NodeID, PeerCATs: s.CATs})
}

// undescribe takes back what [Bridge.describePlanted] said of session id.
func (b *Bridge) undescribe(id datatype.SessionID) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	b.sessions.(plantedSessions).planted.Delete(id)
}

// plantedTarget is the target the reports of subscription id go to; ok is false
// when it has none or ended.
func (b *Bridge) plantedTarget(id uint32) (target subTarget, ok bool) {
	return b.subscriptionTargetOf(b.subscriptionByID(id))
}

// subscriptionTargetOf is the target sub's reports go to.
func (b *Bridge) subscriptionTargetOf(sub *subscription.Subscription) (subTarget, bool) {
	return reportStateOf(sub).live()
}

// plantedTargets counts the live, routed subscriptions.
func (b *Bridge) plantedTargets() (n int) {
	b.reports.rangeTargets(func(any, any) bool { n++; return true })
	return n
}

// setFailedUpdates sets the count of failed updates of subscription id.
func (b *Bridge) setFailedUpdates(id uint32, n int) {
	st := reportStateOf(b.subscriptionByID(id))
	st.mu.Lock()
	defer st.mu.Unlock()
	st.failed = n
}

// failedUpdatesOf is the count of failed updates of subscription id; counted is
// false for none, and for a subscription that ended.
func (b *Bridge) failedUpdatesOf(id uint32) (n any, counted bool) {
	st := reportStateOf(b.subscriptionByID(id))
	if st == nil {
		return nil, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.failed == 0 || st.ended {
		return nil, false
	}
	return st.failed, true
}

// plantReport records that a report of subscription id rides exchange on
// session, its last message counter retransmitted.
func (b *Bridge) plantReport(id uint32, session datatype.SessionID, exchange datatype.ExchangeID, counter datatype.MessageCounter) *owedReport {
	sub := b.subscriptionByID(id)
	owed := &owedReport{counter: counter}
	reportStateOf(sub).rides(sub, reportExchangeKey(session, exchange), owed)
	return owed
}

// reportUnderWay reports whether a report of subscription id with last message
// counter is under way.
func (b *Bridge) reportUnderWay(id uint32, counter datatype.MessageCounter) bool {
	st := reportStateOf(b.subscriptionByID(id))
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.underWay != nil && st.underWay.counter == counter
}

// lastReportExchange is the exchange sub's last report rides.
func lastReportExchange(sub *subscription.Subscription) (mrp.ExchangeKey, bool) {
	st := reportStateOf(sub)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.exchange, st.hasExchange
}

// exchangesOf returns the exchanges the index holds for sub.
func (r *reporter) exchangesOf(sub *subscription.Subscription) (keys []mrp.ExchangeKey) {
	r.exchanges.mu.Lock()
	defer r.exchanges.mu.Unlock()
	for key, s := range r.exchanges.subs {
		if s == sub {
			keys = append(keys, key)
		}
	}
	return slices.Clip(keys)
}

// setChunkTimeoutOverride pins the per-chunk StatusResponse wait bound.
func (r *reporter) setChunkTimeoutOverride(d time.Duration) { r.chunkTimeoutOverride = d }

// locksFree reports whether the reporter's leaf locks are free at this
// moment.
func (r *reporter) locksFree() bool {
	if !r.exchanges.mu.TryLock() {
		return false
	}
	r.exchanges.mu.Unlock()
	if !r.emitMu.TryLock() {
		return false
	}
	r.emitMu.Unlock()
	return true
}
