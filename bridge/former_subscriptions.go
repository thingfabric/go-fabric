// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/observe"
)

// The retries of a peer's former subscriptions follow chip's
// (ComputeTimeSecondsTillNextSubscriptionResumption,
// src/app/InteractionModelEngine.cpp:2238-2254;
// CHIP_CONFIG_SUBSCRIPTION_TIMEOUT_RESUMPTION_MAX_RETRY_INTERVAL_SECS,
// CHIPConfig.h:1832-1859; HandleDeviceConnectionFailure,
// src/app/SubscriptionResumptionSessionEstablisher.cpp:126-165 at 043d5633): the
// pause is formerRetryFirst × (1 + Fibonacci(n)), n the retries so far and
// Fibonacci(0) = 0, and formerRetryMost once n is above 10. The retry that fails as
// the formerRetryLimit-th is the last; an attempt at a start is none.
const (
	formerRetryFirst = 5 * time.Minute
	formerRetryMost  = 6 * time.Hour
	formerRetryLimit = 12
)

// formerRetryPause is the pause before the next attempt after retries of them.
func formerRetryPause(retries int) time.Duration {
	if retries > 10 {
		return formerRetryMost
	}
	a, b := 0, 1
	for range retries {
		a, b = b, a+b
	}
	return formerRetryFirst + time.Duration(a)*formerRetryFirst
}

// formerPeer are the former subscriptions of one peer: it holds them still, as far
// as this node knows, and is not told anything on them.
type formerPeer struct {
	key peerKey
	// recs are the subscriptions, the one that became former last at the end.
	recs []subscription.PeerSubscription
	// lapsed says that one ended in this run, for reports the peer did not answer,
	// and since when, on the clock's monotonic reading: a session the peer has not
	// used after that is not taken for a way to it.
	lapsed bool
	since  time.Duration
	// retries counts the attempts a timer began since the peer was reached last.
	retries int
	// trying: an attempt runs, which alone begins the next timer.
	trying bool
	timer  clock.Timer
}

// formerSubscriptions are the subscriptions that are to be re-established: those of
// the run before, and those this run gave up because the peer did not answer. One
// leaves the set when it runs again, when the peer does not know it any more, when
// the peer subscribes anew, with its fabric, and after the last attempt. What is
// in the set has its row in the store, so that the next run tries it too.
type formerSubscriptions struct {
	// mu guards the fields below but tries. It is a leaf lock.
	mu    sync.Mutex
	peers []*formerPeer
	// gone are the subscriptions that left the set while nobody could write to the
	// store: their rows are still to be deleted ([Bridge.forgetGoneRows]).
	gone []uint32
	// stopped: the bridge stops, and no attempt begins any more.
	stopped bool
	// tries are the attempts a timer began; one is added under mu while not stopped.
	tries sync.WaitGroup
}

func (f *formerSubscriptions) peerLocked(k peerKey) *formerPeer {
	for _, p := range f.peers {
		if p.key == k {
			return p
		}
	}
	return nil
}

// addLocked puts rec into the set, in place of an entry with its id.
func (f *formerSubscriptions) addLocked(rec subscription.PeerSubscription) *formerPeer {
	k := peerKey{fabricIndex: rec.FabricIndex, nodeID: rec.PeerNodeID}
	p := f.peerLocked(k)
	if p == nil {
		p = &formerPeer{key: k}
		f.peers = append(f.peers, p)
	}
	p.removeLocked(rec.SubscriptionID)
	p.recs = append(p.recs, rec)
	return p
}

func (p *formerPeer) removeLocked(id uint32) {
	p.recs = slices.DeleteFunc(p.recs, func(r subscription.PeerSubscription) bool { return r.SubscriptionID == id })
}

func (p *formerPeer) stopLocked() {
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
}

// dropPeersLocked takes the peers del matches out of the set.
func (f *formerSubscriptions) dropPeersLocked(del func(*formerPeer) bool) (ids []uint32) {
	f.peers = slices.DeleteFunc(f.peers, func(p *formerPeer) bool {
		if !del(p) {
			return false
		}
		p.stopLocked()
		for _, r := range p.recs {
			ids = append(ids, r.SubscriptionID)
		}
		return true
	})
	return ids
}

// load makes recs, in the store's order, the whole set.
func (f *formerSubscriptions) load(recs []subscription.PeerSubscription) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropPeersLocked(func(*formerPeer) bool { return true })
	f.gone = nil
	for _, rec := range recs {
		f.addLocked(rec)
	}
}

// lapse adds a subscription that ended in this run, for what the peer did not
// answer. A fabric has at most limit of them, 0 for no limit: the oldest goes.
func (f *formerSubscriptions) lapse(rec subscription.PeerSubscription, now time.Duration, limit int) *formerPeer {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.addLocked(rec)
	p.lapsed, p.since = true, now
	count := 0
	for _, o := range f.peers {
		if o.key.fabricIndex == rec.FabricIndex {
			count += len(o.recs)
		}
	}
	if limit > 0 && count > limit {
		for _, o := range f.peers {
			if o.key.fabricIndex != rec.FabricIndex || len(o.recs) == 0 || o == p && len(o.recs) == 1 {
				continue
			}
			f.gone = append(f.gone, o.recs[0].SubscriptionID)
			o.recs = slices.Delete(o.recs, 0, 1)
			break
		}
	}
	return p
}

// holds reports whether the subscription is in the set: its row stays.
func (f *formerSubscriptions) holds(id uint32) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.peers, func(p *formerPeer) bool {
		return slices.ContainsFunc(p.recs, func(r subscription.PeerSubscription) bool { return r.SubscriptionID == id })
	})
}

// count is how many subscriptions are in the set.
func (f *formerSubscriptions) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.peers {
		n += len(p.recs)
	}
	return n
}

// forget takes one subscription out of the set; its row is the caller's.
func (f *formerSubscriptions) forget(id uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.peers {
		p.removeLocked(id)
	}
}

// drop takes the subscriptions of p that del matches out of the set, and has their
// rows deleted.
func (f *formerSubscriptions) drop(p *formerPeer, del func(id uint32) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p.recs = slices.DeleteFunc(p.recs, func(r subscription.PeerSubscription) bool {
		if !del(r.SubscriptionID) {
			return false
		}
		f.gone = append(f.gone, r.SubscriptionID)
		return true
	})
}

// peerSubscribes ends the attempts for a peer that subscribes by itself.
func (f *formerSubscriptions) peerSubscribes(k peerKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gone = append(f.gone, f.dropPeersLocked(func(p *formerPeer) bool { return p.key == k })...)
}

// forgetFabric ends the attempts for a fabric's peers; the rows are the caller's.
func (f *formerSubscriptions) forgetFabric(i datatype.FabricIndex) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropPeersLocked(func(p *formerPeer) bool { return p.key.fabricIndex == i })
}

func (f *formerSubscriptions) takeGone() []uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := f.gone
	f.gone = nil
	return ids
}

// stop lets no attempt begin any more. The set stays: its rows are the next run's.
func (f *formerSubscriptions) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
	for _, p := range f.peers {
		p.stopLocked()
	}
}

// claimLocked begins an attempt for p, unless one runs, p left the set or the
// bridge stops.
func (f *formerSubscriptions) claimLocked(p *formerPeer) bool {
	if f.stopped || p.trying || !slices.Contains(f.peers, p) {
		return false
	}
	p.stopLocked()
	p.trying = true
	return true
}

// claimAll begins an attempt for every peer none runs for.
func (f *formerSubscriptions) claimAll() []*formerPeer {
	f.mu.Lock()
	defer f.mu.Unlock()
	var claimed []*formerPeer
	for _, p := range f.peers {
		if f.claimLocked(p) {
			claimed = append(claimed, p)
		}
	}
	return claimed
}

// records are p's subscriptions now, none once p left the set.
func (f *formerSubscriptions) records(p *formerPeer) []subscription.PeerSubscription {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.peers, p) {
		return nil
	}
	return slices.Clone(p.recs)
}

// next says how an attempt for p goes on: the pause until the next one, and the
// attempts so far; ok false when there is none to be.
func (f *formerSubscriptions) next(p *formerPeer) (pause time.Duration, retries int, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped || p.trying || p.timer != nil || len(p.recs) == 0 || !slices.Contains(f.peers, p) {
		return 0, 0, false
	}
	return formerRetryPause(p.retries), p.retries, true
}

// finish ends an attempt for p. A peer with nothing left leaves the set, and so
// does one the last attempt did not reach: gaveUp are its subscriptions then.
func (f *formerSubscriptions) finish(p *formerPeer) (gaveUp []uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p.trying = false
	last := p.retries >= formerRetryLimit && !f.stopped
	if len(p.recs) > 0 && !last {
		return nil
	}
	gaveUp = f.dropPeersLocked(func(o *formerPeer) bool { return o == p })
	f.gone = append(f.gone, gaveUp...)
	return gaveUp
}

// keepFormer puts sub, which the peer did not answer, into the set of former
// subscriptions before it is closed, so that its row stays; nil when nothing
// is recorded of it: persistence is off, or it is no CASE peer's.
func (b *Bridge) keepFormer(sub *subscription.Subscription, target subTarget) *formerPeer {
	if _, enabled := b.resumption.persistence(); !enabled || !recordable(target) {
		return nil
	}
	limit := 0
	if m := b.subscriptionManagerLocked(); m != nil {
		limit = m.MaxSubscriptionsPerFabric()
	}
	return b.resumption.former.lapse(peerRecordOf(sub, target), b.clk().Monotonic(), limit)
}

// recordable reports whether a subscription of target is recorded: one of a CASE
// session whose fabric and peer are known.
func recordable(target subTarget) bool {
	s := target.subject
	return !s.IsPASE() && s.Fabric != 0 && s.Fabric != endpoint.FabricIndexUnresolvable && s.NodeID != 0
}

// peerRecordOf is the record of sub. The identity is the session's — fabric and peer
// node — not the request header's, which carries no source node id on a secure
// session.
func peerRecordOf(sub *subscription.Subscription, target subTarget) subscription.PeerSubscription {
	rec := sub.PeerSubscription(target.subject.FabricFiltered)
	rec.FabricIndex = target.subject.Fabric
	rec.PeerNodeID = target.subject.NodeID
	return rec
}

// armFormer has p tried again after its pause, which it returns; false when
// nothing of it is left to try, or the bridge stops.
func (b *Bridge) armFormer(p *formerPeer) (pause time.Duration, retries int, ok bool) {
	f := &b.resumption.former
	pause, retries, ok = f.next(p)
	if !ok {
		return 0, 0, false
	}
	timer := b.clk().AfterFunc(pause, func() { b.retryFormer(p) })
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped || p.trying || p.timer != nil || !slices.Contains(f.peers, p) {
		timer.Stop()
		return 0, 0, false
	}
	p.timer = timer
	return pause, retries, true
}

// retryFormer is the timer's attempt for p, on a goroutine of its own that Stop
// waits for.
//
//nolint:contextcheck // it runs under the bridge's context, not under that of the report that armed the timer
func (b *Bridge) retryFormer(p *formerPeer) {
	f := &b.resumption.former
	f.mu.Lock()
	claimed := f.claimLocked(p)
	if claimed {
		p.retries++
		f.tries.Add(1)
	}
	f.mu.Unlock()
	if !claimed {
		return
	}
	go func() {
		defer f.tries.Done()
		b.reestablishPeers(b.handlerContext(), []*formerPeer{p})
	}()
}

// formerPeerLink obtains a session with p: one it uses, otherwise a new one. A
// session the reports went unanswered on is as good as none until the peer is heard
// on it: one that restarted does not know it.
func (b *Bridge) formerPeerLink(ctx context.Context, p *formerPeer) (peerLink, error) {
	f := &b.resumption.former
	f.mu.Lock()
	lapsed, since := p.lapsed, p.since
	f.mu.Unlock()
	if link, ok := b.existingPeerSession(p.key.fabricIndex, p.key.nodeID); ok && (!lapsed || b.heardSince(link.sessionID, since)) {
		return link, nil
	}
	return b.dialPeer(ctx, p.key.fabricIndex, p.key.nodeID)
}

// heardSince reports whether the peer sent on the session after t, on the clock's
// monotonic reading.
func (b *Bridge) heardSince(id datatype.SessionID, t time.Duration) bool {
	e, ok := (&PeerSession{b: b, link: peerLink{sessionID: id}}).entry()
	if !ok {
		return false
	}
	at, ok := e.LastPeerActivityMonotonic()
	return ok && at > t
}

// forgetGoneRows deletes the rows of the subscriptions that left the former ones
// while nobody could write to the store.
func (b *Bridge) forgetGoneRows(ctx context.Context) {
	ids := b.resumption.former.takeGone()
	if len(ids) == 0 {
		return
	}
	m := b.subscriptionManagerLocked()
	b.resumption.storeMu.Lock()
	defer b.resumption.storeMu.Unlock()
	for _, id := range ids {
		if m != nil {
			if _, err := m.Get(id); err == nil {
				continue // it runs again, under its id
			}
		}
		b.deleteRowLocked(ctx, id)
	}
}

// storeCall is fn, a call of the subscription store that changes rows. The
// subscription stands whatever the store does, so a panic is logged and counted here
// and is an error like the store's own.
func (b *Bridge) storeCall(fn func() error) error {
	err := observe.Caught(fn)
	if p := observe.PanicIn(err); p != nil {
		p.Log(b.logger, "matter.bridge.panic", "subscription_store")
		b.panicRecovered()
	}
	return err
}

// deleteRowLocked deletes one row; b.resumption.storeMu is held. The call outlives
// ctx's cancellation and is bounded by subscriptionStoreTimeout.
func (b *Bridge) deleteRowLocked(ctx context.Context, id uint32) bool {
	st, enabled := b.resumption.persistence()
	if !enabled {
		return false
	}
	ctx, cancel := clock.WithTimeout(context.WithoutCancel(ctx), b.clk(), subscriptionStoreTimeout)
	defer cancel()
	if err := b.storeCall(func() error { return st.DeleteServerSubscription(ctx, id) }); err != nil {
		b.logger.WarnContext(ctx, "matter.subscription.persist.delete",
			slog.Int("subscription_id", int(id)),
			slog.Any("err", err))
		b.resumption.forgetRowsLocked()
		return false
	}
	b.resumption.noteDeletedLocked(func(x persistedRow) bool { return x.subscriptionID == id })
	return true
}
