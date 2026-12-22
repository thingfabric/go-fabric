// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// defaultRequest is the default subscription — every attribute, every
// event urgent, fabric-filtered, replacing our other subscriptions —
// narrowed by the stored options (the options branch of
// NetworkClient.#defaultSubscribe, NetworkClient.ts:265-271 at effbe2151).
// The caller holds the lock.
func (n *Node) defaultRequest() SubscribeRequest {
	r := SubscribeRequest{
		Attributes:           []AttributePath{{}},
		Events:               []EventPath{{IsUrgent: true}},
		ReplaceSubscriptions: true,
	}
	if o := n.settings.defaultSubscription; o != nil {
		if o.Attributes != nil {
			r.Attributes = slices.Clone(o.Attributes)
		}
		if o.Events != nil {
			r.Events = slices.Clone(o.Events)
		}
		r.NoFabricFilter = o.NoFabricFilter
		r.ReplaceSubscriptions = !o.KeepSubscriptions
		r.MinIntervalFloor, r.MaxIntervalCeiling = o.MinIntervalFloor, o.MaxIntervalCeiling
	}
	return r
}

// endDefaultSubscription ends the default subscription and reports it not
// subscribed if it was reported subscribed. Mirrors matter.js
// NetworkClient.#endDefaultSubscription
// (packages/node/src/behavior/system/network/NetworkClient.ts:243-252 at
// effbe2151). A subscription that closes before it was adopted was never
// reported subscribed — matter.js's subscriptionActive reads false while
// activeSubscription is unset (NetworkClient.ts:362-367) — so it ends
// without an announcement, whatever its ActiveChanged latched.
func (n *Node) endDefaultSubscription(ctx context.Context) {
	owner := n.lockSubOwner()
	s, wasActive := n.sub, n.subReported
	n.sub, n.subOwner, n.subReported, n.subLatched = nil, nil, false, false
	n.mu.Unlock()
	if wasActive {
		n.announceSubscriptionStatus(ctx, false, nil)
	}
	owner.unlockAnnounce()
	if s != nil {
		s.Close()
	}
}

// dropSubOwner clears owner, a default subscription whose subscribe
// failed, when it is still current; it was never adopted, so there is
// nothing to announce. It takes owner's announce lock as every ender does
// (lockSubOwner).
func (n *Node) dropSubOwner(owner *subscriptionOwner) {
	owner.announce.Lock()
	defer owner.announce.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.subOwner == owner {
		n.subOwner, n.subLatched = nil, false
	}
}

// lockSubOwner takes the announce lock of the current default
// subscription's owner, then n.mu, and returns the owner with n.mu held and
// n.subOwner still naming it (nil when there is none). An ender clears the
// owner and announces the end under that lock, so every announcement of
// one owner — its ActiveChanged, its adoption's, its end — is serialised
// and the end's is the last. The order is owner.announce before n.mu,
// everywhere.
func (n *Node) lockSubOwner() *subscriptionOwner {
	for {
		n.mu.RLock()
		owner, seam := n.subOwner, n.subOwnerLocking
		n.mu.RUnlock()
		if owner != nil && seam != nil {
			seam()
		}
		owner.lockAnnounce()
		n.mu.Lock()
		if n.subOwner == owner {
			return owner
		}
		n.mu.Unlock()
		owner.unlockAnnounce()
	}
}

// syncAutoSubscribe is NetworkClient.#syncAutoSubscribe with the node's
// autoSubscribe, serialised with the other reactions (subSync, the
// subscriptionChanges queue, NetworkClient.ts:114-116 at effbe2151).
func (n *Node) syncAutoSubscribe(ctx context.Context) error {
	n.subSync.Lock()
	defer n.subSync.Unlock()
	return n.syncAutoSubscribeLocked(ctx, nil)
}

// syncAutoSubscribeLocked is NetworkClient.#syncAutoSubscribe
// (NetworkClient.ts:131-238 at effbe2151): a newly commissioned node reads
// the default subscription's paths once (:143-153, unless NoInitialRead);
// then, when a subscription is desired and none is held, the default
// subscription is established, sustained, with the event minimum past the
// highest event seen and a bootstrap read unless the initial read ran
// (:164-206); when none is desired the held one ends (:159-162). desire
// overrides the node's autoSubscribe (desiredState, :131). The caller
// holds subSync.
func (n *Node) syncAutoSubscribeLocked(ctx context.Context, desire *bool) error {
	n.mu.Lock()
	desired := n.settings.autoSubscribe && !n.settings.disabled
	if desire != nil {
		desired = *desire && !n.settings.disabled
	}
	newly := n.newlyCommissioned
	if n.cfg.NoInitialRead {
		n.newlyCommissioned = false
	}
	req := n.defaultRequest()
	held := n.subOwner != nil
	n.mu.Unlock()
	didRead := false
	if newly && !n.cfg.NoInitialRead {
		// The newly-commissioned read emits its events and raises the
		// cursor (NetworkClient.ts:303-308, emitEvents: true). The flag is
		// cleared once the read succeeded: a read that failed is made
		// again, as that read, by the next sync (SetAutoSubscribe,
		// SetDefaultSubscription, or Stop and Start). A failed read applied
		// nothing, so its events and cursor are not ahead. While the flag
		// stands a sync toward off reads first too, so it fails as long as
		// the peer does not answer; Stop, then the change, is the way out. A module rule (review II, R2-P6-err-2363; Fable
		// fact note fable-6b-w2 G1): matter.js clears the flag before its
		// read (packages/node/src/behavior/system/network/
		// NetworkClient.ts:147-150 at effbe2151). The caller holds subSync,
		// so no other sync runs meanwhile.
		if _, err := n.read(ctx, ReadRequest{Attributes: req.Attributes, Events: req.Events, NoFabricFilter: req.NoFabricFilter}, true); err != nil {
			return err
		}
		n.mu.Lock()
		n.newlyCommissioned = false
		n.mu.Unlock()
		didRead = true
	}
	if desired == held {
		return nil
	}
	if !desired {
		n.endDefaultSubscription(ctx) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		return nil
	}
	return n.establishDefaultSubscription(ctx, req, didRead)
}

// SetDefaultSubscription replaces the node's default subscription and
// persists it with the node's settings; nil is the default (every
// attribute, every event urgent, fabric filtered). The held default
// subscription ends, the cache adopts the new request's fabric filter
// ([Node.adoptDefaultFabricFilter]) and, when the node is started and
// keeps a default subscription, the new one is established — matter.js
// NetworkClient.#handleDefaultSubscriptionChange
// (packages/node/src/behavior/system/network/NetworkClient.ts:118-129 at
// effbe2151), a reaction to the defaultSubscription state that runs one at
// a time with Start and [Node.SetAutoSubscribe] (:114-116, :93-98). An
// unchanged request is nothing.
//
// The adoption waits, within ctx, for the node's queued report jobs —
// their store writes and hooks (the observers) — so a hook must not call
// SetDefaultSubscription. When ctx ends while jobs are still queued — a
// hook that blocks — it returns ctx's error and the request is not
// replaced: the settings, stored ones included, name the default
// subscription they named before, and the cache keeps its fabric filter,
// so the two agree. The default subscription a started node held has
// ended, as after an establishment that failed; the same call again
// makes the change and establishes the new one.
//
// The same holds for the initial read of a newly commissioned node, which
// runs before the held subscription ends: when it fails, the error is
// returned and the request is not replaced — the settings, stored ones
// included, name the previous request, the held subscription stands and
// the cache keeps its filter. Every error therefore means "not
// replaced". matter.js runs the same steps in the same order as a state
// reaction with no caller to tell (NetworkClient.ts:118-128, :131-162 at
// effbe2151); the uniform error contract is this method's own.
func (n *Node) SetDefaultSubscription(ctx context.Context, o *SubscribeOptions) error {
	n.subSync.Lock()
	defer n.subSync.Unlock()
	n.mu.Lock()
	if sameSubscribeOptions(n.settings.defaultSubscription, o) {
		n.mu.Unlock()
		return nil
	}
	before := n.settings.defaultSubscription
	n.settings.defaultSubscription = o.clone()
	if err := n.saveSettingsLocked(); err != nil { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		n.settings.defaultSubscription = before
		n.mu.Unlock()
		return err
	}
	started := n.started && !n.closing
	n.mu.Unlock()
	// notReplaced puts the previous request back: the one whose filter the
	// cache still has is the node's again, so a later start or change
	// adopts from a state that agrees with itself.
	notReplaced := func(err error) error { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		n.mu.Lock()
		n.settings.defaultSubscription = before
		perr := n.saveSettingsLocked()
		n.mu.Unlock()
		n.recompute()
		return errors.Join(err, perr)
	}
	if started {
		off := false
		if err := n.syncAutoSubscribeLocked(ctx, &off); err != nil {
			return notReplaced(err)
		}
	}
	if err := n.adoptDefaultFabricFilter(ctx); err != nil {
		return notReplaced(err)
	}
	if !started {
		return nil
	}
	err := n.syncAutoSubscribeLocked(ctx, nil)
	n.recompute() //nolint:contextcheck // connection state is derived: its observers get the node's values, not this caller's ctx
	return err
}

// DefaultSubscription is the node's default subscription as set, nil for
// the default ([Node.SetDefaultSubscription]).
func (n *Node) DefaultSubscription() *SubscribeOptions {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.settings.defaultSubscription.clone()
}

// sameSubscribeOptions reports whether two default subscriptions are the
// same request (their stored forms are equal).
func sameSubscribeOptions(a, b *SubscribeOptions) bool {
	if a == nil || b == nil {
		return a == b
	}
	ea, errA := encodeSubscribeOptions(a)
	eb, errB := encodeSubscribeOptions(b)
	return errA == nil && errB == nil && bytes.Equal(ea, eb)
}

// adoptDefaultFabricFilter makes the fabric filter the default
// subscription sends the filter of the node's cache. The node still starts
// and subscribes after a storage failure: when the cache keeps the other
// filter, it takes no data from that subscription until the switch
// succeeds at the next start or the next change of the default
// subscription. Mirrors matter.js NetworkClient.#adoptFabricFilter
// (packages/node/src/behavior/system/network/NetworkClient.ts:274-298 at
// effbe2151): a record that failed while the filter is already the cache's
// is a warning, a failed switch an error. The caller holds subSync.
//
// Its error is ctx's and nothing else: ctx ended while the node's report
// jobs were still queued, the adoption did not begin, and the caller
// answers with it — a storage failure is logged here and is no error of
// the caller's, so the two are never taken for each other.
func (n *Node) adoptDefaultFabricFilter(ctx context.Context) error {
	n.mu.RLock()
	filtered := !n.defaultRequest().NoFabricFilter
	n.mu.RUnlock()
	begun, err := n.adoptFabricFilter(ctx, filtered)
	if !begun {
		return err
	}
	if err == nil {
		return nil
	}
	n.mu.RLock()
	kept := n.s.cacheFabricFiltered() == filtered
	n.mu.RUnlock()
	if kept {
		n.log.WarnContext(ctx, "matter.controller.client.fabric_filter_record_failed", slog.String("node", n.cfg.ID), slog.Bool("fabric_filtered", filtered), slog.Any("err", err))
		return nil
	}
	n.log.ErrorContext(ctx, "matter.controller.client.fabric_filter_switch_failed", slog.String("node", n.cfg.ID), slog.Bool("fabric_filtered", filtered), slog.Any("err", err))
	return nil
}

// adoptFabricFilter makes filtered the fabric filter of the cache; calls
// run one after the other. Data versions do not depend on the fabric
// filter, but cached values of fabric-scoped data do: when the cache was
// filled under the other filter every cached data version becomes unknown,
// in memory and in the store, while the values stay, and the next full
// report refreshes them. A cache without a recorded filter is trusted to
// hold data of the first filter adopted, which is recorded, its versions
// kept. Each change starts a new epoch, so an interaction that began
// before it records no data version. A failed store write is returned and
// the old record stays — written last, so the next attempt forgets the
// versions again. Mirrors matter.js ClientStructure.adoptFabricFilter
// (packages/node/src/node/client/ClientStructure.ts:357-404 at effbe2151).
//
// The drain it starts with ends with ctx, and it is the adoption's first
// step: when ctx ends while jobs are still queued (a hook that blocks),
// begun is false, err is ctx's and nothing was adopted — no version
// forgotten, no filter recorded, no epoch started. With begun true err is
// the store's. The callers (Start, SetDefaultSubscription) tell the two
// apart by begun, never by the error's value.
func (n *Node) adoptFabricFilter(ctx context.Context, filtered bool) (begun bool, err error) {
	n.adoptMu.Lock()
	defer n.adoptMu.Unlock()
	// The deferred report writes and a flush in hand land before a
	// version is forgotten (DatasourceCache.ts:324-325).
	if err := n.jobs.waitContext(ctx); err != nil {
		return false, err
	}
	return true, n.adoptFabricFilterDrained(filtered) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
}

// adoptFabricFilterDrained is adoptFabricFilter past its drain. The
// caller holds adoptMu.
func (n *Node) adoptFabricFilterDrained(filtered bool) error {
	n.persist.flushMu.Lock()
	defer n.persist.flushMu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	s := n.s
	recorded := s.recordedFabricFiltered
	if recorded != nil && *recorded == filtered {
		return nil
	}
	if recorded == nil {
		if s.cacheFabricFiltered() != filtered {
			s.epoch = &epoch{trusted: true}
		}
		return n.recordCacheFabricFilteredLocked(filtered)
	}
	s.epoch = &epoch{trusted: false}
	defer func() { s.epoch = &epoch{trusted: true} }()
	for _, epNo := range slices.Sorted(maps.Keys(s.endpoints)) {
		ep := s.endpoints[epNo]
		for _, id := range slices.Sorted(maps.Keys(ep.clusters)) {
			// Also when unknown in memory only: the store can still hold a
			// version of the old filter (:381).
			if c := ep.clusters[id]; c.cache != nil {
				if err := c.cache.forgetVersion(); err != nil {
					return err
				}
			}
		}
	}
	return n.recordCacheFabricFilteredLocked(filtered)
}

// recordCacheFabricFilteredLocked records the cache's fabric filter in the
// store — ClientNodeStore.recordCacheFabricFiltered
// (packages/node/src/storage/client/ClientNodeStore.ts:88-97 at effbe2151),
// in the settings' entry. The caller holds n.mu.
func (n *Node) recordCacheFabricFilteredLocked(filtered bool) error {
	if n.erased {
		return nil
	}
	e := tlv.NewEncoder()
	e.PutBool(tlv.AnonymousTag(), filtered)
	b, err := e.Bytes()
	if err == nil {
		err = n.store.SaveEntries(n.persist.storeIO(), n.cfg.ID, map[store.SettingKey]entryFields{entrySettings: {settingCacheFabricFiltered: b}})
	}
	if err != nil {
		return err
	}
	n.s.recordedFabricFiltered = &filtered
	return nil
}

// establishDefaultSubscription establishes the default subscription of
// req, sustained, and adopts it while it is still current — the tail of
// NetworkClient.#syncAutoSubscribe (NetworkClient.ts:131-238 at effbe2151).
func (n *Node) establishDefaultSubscription(ctx context.Context, req SubscribeRequest, didRead bool) error {
	sreq := req
	sreq.Sustain = true
	n.mu.RLock()
	sreq.EventFilters = []EventMinimumNumber{{EventMin: n.settings.nextEventMin()}}
	n.mu.RUnlock()
	// Mirrors matter.js NetworkClient.ts:164-173: the default subscription
	// emits events (and raises the cursor) only while it is current.
	owner := &subscriptionOwner{}
	isCurrent := func() bool {
		n.mu.RLock()
		defer n.mu.RUnlock()
		return n.subOwner == owner
	}
	if !didRead {
		sreq.BootstrapRead = func(ctx context.Context) error { return n.bootstrapRead(ctx, req, isCurrent()) }
	}
	var sub *Subscription
	// The callbacks act only while this is the node's default
	// subscription, so a replaced or ended one never acts for its
	// successor (NetworkClient.ts:166-167, :179-205, :208-237 at effbe2151).
	alive := func(ctx context.Context) {
		n.mu.RLock()
		current := n.subOwner == owner
		n.mu.RUnlock()
		if !current {
			return
		}
		n.noteICDActive()
		n.queueAlive(ctx, owner, true)
	}
	n.icdSustainHooks(&sreq)
	sreq.Updated = func(ctx context.Context, _ *Report) error { alive(ctx); return nil }
	sreq.KeepaliveReceived = alive
	sreq.Closed = func(ctx context.Context) { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		if isCurrent() {
			n.endDefaultSubscription(ctx)
		}
	}
	// The status is announced only for the adopted subscription, and only
	// while it is current: matter.js observes `active` once
	// activeSubscription is set (NetworkClient.ts:225-228 at effbe2151).
	// Before adoption the value is latched for adoptDefaultSubscription,
	// not dropped: here the subscription's loop runs on its own goroutine
	// and can go active before adoption (adoptDefaultSubscription). Every
	// call is latched or announced, never both; owner.announce orders the
	// announcements after the adoption's. Repeats of true are announced, as
	// the subscription's mode-flip re-announce needs (setActive).
	sreq.ActiveChanged = func(ctx context.Context, active bool) { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		owner.announce.Lock()
		defer owner.announce.Unlock()
		n.mu.Lock()
		if n.subOwner != owner {
			n.mu.Unlock()
			return
		}
		if sub == nil {
			n.subLatched = active
			n.mu.Unlock()
			return
		}
		n.subReported = active
		n.mu.Unlock()
		n.announceSubscriptionStatus(ctx, active, owner)
	}
	// A Stop (or Close) that ran during the initial read leaves the node
	// stopped: no default subscription is established on it. Mirrors
	// matter.js NetworkClient.ts:113-131 (each sync re-reads the node's
	// runtime) (W4-ctlim-09).
	n.mu.Lock()
	if !n.started || n.closing {
		n.mu.Unlock()
		return nil
	}
	n.subOwner, n.subLatched = owner, false
	n.mu.Unlock()
	s, err := n.subscribe(ctx, sreq, isCurrent)
	if err != nil {
		n.dropSubOwner(owner)
		return err
	}
	// Ended or replaced while it was being established — Stop cleared the
	// owner: the new subscription closes instead of running on a stopped
	// node (NetworkClient.ts:219-223 at effbe2151, W4-ctlim-09).
	if !n.adoptDefaultSubscription(s, &sub, owner) { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		s.Close()
	}
	return nil
}

// announceSubscriptionStatus is subscriptionStatusChanged with its
// reactions (NetworkClient.ts:226-235): the status hook, the ICD client,
// and on going live the alive hook of owner's subscription and a flush of
// the cache.
func (n *Node) announceSubscriptionStatus(ctx context.Context, active bool, owner *subscriptionOwner) {
	fire(ctx, n, "subscription_status_changed", &n.on.subscriptionStatusChanged, &n.all.subscriptionStatusChanged, active)
	if n.icd != nil {
		n.icd.onSubscriptionActive(active)
	}
	if active {
		// matter.js goes live only once the priming report's updated has
		// drained (ClientInteraction.ts:1198-1199, SustainedSubscription.ts:224,
		// :282 at effbe2151), and emits alive after that, unconditionally
		// (NetworkClient.ts:226-236 at effbe2151); here the priming report's
		// hooks may still be queued, so the alive queues behind them. It
		// needs no subscription id, and it is the only alive of a
		// subscription going live: the priming report's was dropped when it
		// was queued (see queueAlive).
		n.queueAlive(ctx, owner, false)
		if n.cfg.FlushInterval > 0 {
			n.persist.flush() //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		}
	}
	n.recompute() //nolint:contextcheck // connection state is derived: its observers get the node's values, not this caller's ctx
}

// queueAlive tells the subscription-alive observers on the node's job queue, behind
// the store writes and hooks of the reports before it: matter.js's
// updated iterates the whole mutate — its drained queue, the structural
// announcements, the delayed events — before it emits subscriptionAlive
// (packages/node/src/behavior/system/network/NetworkClient.ts:179-190,
// packages/node/src/node/client/ClientStructure.ts:496-511 at effbe2151),
// so a consumer's batch end follows every change and event of the batch.
// Called inline, it ran before the report's EndpointInstalled and Event
// hooks, and the camera service's sweep missed an endpoint the batch added
// (brief FP2 §2). A keepalive's alive queues behind the reports before it.
//
// matter.js gates a report's alive on the subscription id
// (NetworkClient.ts:179-191 at effbe2151), and the id is assigned only after
// the priming report's updated returned (ClientInteraction.ts:1099 before
// :1102, SustainedSubscription.ts:224 before :226 at effbe2151): the
// priming report emits no alive, and a subscription going live emits
// exactly one, the going-live one. Here the report's hooks drain later, on
// the job queue, by when the SubscribeResponse has usually set the id, so
// a report's alive (needID) is decided by the id when it is queued — while
// the report's Updated runs, before the SubscribeResponse is read — not
// when its job runs. The job still asks whether owner's subscription is
// the node's, so a subscription ended meanwhile (Stop, a replacement)
// emits no alive for its successor.
func (n *Node) queueAlive(ctx context.Context, owner *subscriptionOwner, needID bool) {
	if needID {
		n.mu.RLock()
		s := n.sub
		n.mu.RUnlock()
		if s == nil || s.ID() == interaction.NoSubscription {
			return
		}
	}
	n.jobs.enqueue(func() {
		n.mu.RLock()
		current := n.subOwner == owner
		n.mu.RUnlock()
		if !current {
			return
		}
		// The registry's own reaction runs before the observers (D6 of
		// brief AL): the fabric label it reconciles once per start
		// (label.go).
		if r := n.owner; r != nil && n.latchLabel() {
			r.goWork(func() { r.reconcileLabel(n) })
		}
		fire(ctx, n, "subscription_alive", &n.on.subscriptionAlive, &n.all.subscriptionAlive, struct{}{})
	})
}

// subscriptionOwner is the identity of one default subscription; not
// zero-sized, so two owners never share an address. announce serialises
// its status announcements: the subscription's ActiveChanged and the
// adoption's.
type subscriptionOwner struct{ announce sync.Mutex }

// lockAnnounce takes o's announce lock; a nil owner has none.
func (o *subscriptionOwner) lockAnnounce() {
	if o != nil {
		o.announce.Lock()
	}
}

// unlockAnnounce releases what lockAnnounce took.
func (o *subscriptionOwner) unlockAnnounce() {
	if o != nil {
		o.announce.Unlock()
	}
}

// adoptDefaultSubscription makes s the default subscription, also in the
// caller's own variable its callbacks compare against, and announces it
// active when its ActiveChanged latched true before adoption.
//
// The announcement at adoption is not matter.js's: matter.js announces
// only through the `active` observer it adds after adoption, which does
// not replay the current value, and its subscription cannot go live
// before that observer is added (the exchange completes only after the
// adoption's continuation ran). Here the subscription's loop starts on
// its own goroutine and can go active before n.sub names it; announcing
// the latched value at adoption restores matter.js's observable order —
// adopted, then status true, then alive. The latch is taken in the
// n.mu section that sets n.sub, so each ActiveChanged is either latched
// here or announced by the hook, and owner.announce keeps a later hook
// announcement, and an ender's (lockSubOwner), from overtaking this one.
// announceSubscriptionStatus also gives the ICD client the edge it may
// have missed while SubscriptionActive read false.
//
// It adopts s only while owner is current, checked under the lock that
// Stop clears the owner under, and reports whether it did.
func (n *Node) adoptDefaultSubscription(s *Subscription, own **Subscription, owner *subscriptionOwner) bool {
	owner.announce.Lock()
	defer owner.announce.Unlock()
	n.mu.Lock()
	if n.subOwner != owner {
		n.mu.Unlock()
		return false
	}
	*own, n.sub = s, s
	active := n.subLatched
	n.subLatched = false
	if active {
		n.subReported = true
	}
	seam := n.adoptAnnouncing
	n.mu.Unlock()
	if active {
		if seam != nil {
			seam()
		}
		n.announceSubscriptionStatus(n.values(), true, owner)
	}
	return true
}

// bootstrapRead is the read a sustained default subscription performs
// before its first attempt — SustainedSubscription.ts:187-204 reading the
// subscription's request, its version filters and event minimum, and
// handing the result to the request's updated (here: the image).
func (n *Node) bootstrapRead(ctx context.Context, req SubscribeRequest, emitEvents bool) error {
	sc := newScope(req.Attributes, req.NoFabricFilter)
	n.mu.RLock()
	r := ReadRequest{
		Attributes: req.Attributes, Events: req.Events, NoFabricFilter: req.NoFabricFilter,
		EventFilters:       []EventMinimumNumber{{EventMin: n.settings.nextEventMin()}},
		DataVersionFilters: n.s.withKnownVersions(sc, nil, false),
	}
	in := n.s.epoch
	n.mu.RUnlock()
	ia, err := n.interaction()
	if err != nil {
		return err
	}
	rep, err := ia.Read(ctx, r)
	if err != nil {
		return err
	}
	n.applyIn(n.values(), sc, rep, emitEvents, in) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	return nil
}

// SubscriptionActive reports whether the default subscription holds an
// established subscription (NetworkClient.ts:362-367 at effbe2151).
func (n *Node) SubscriptionActive() bool {
	n.mu.RLock()
	s := n.sub
	n.mu.RUnlock()
	return s != nil && s.Active()
}

// observePeer binds the peer's signals (NetworkClient.ts:85-88 at
// effbe2151): an unresponsive establishment sets the likely-offline latch
// (:404-407), a new session clears it (:414-417), a deleted session and a
// change of the peer's operational service recompute the connection state —
// the service's addresses decide whether the peer has any address to try
// (:87-88, :390-392).
func (n *Node) observePeer() func() {
	p := n.peer()
	if p == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	if svc := p.Service(); svc != nil {
		changes := svc.Changes(ctx)
		go func() {
			for range changes {
				n.recompute()
			}
		}()
	}
	stopAdded := p.OnSessionAdded(func(*exchange.Session) {
		n.mu.Lock()
		n.likelyOffline = false
		n.mu.Unlock()
		n.recompute()
	})
	stopDeleted := p.OnSessionDeleted(func(*exchange.Session) { n.recompute() })
	stopUnresponsive := p.OnEstablishmentUnresponsive(func() {
		n.mu.Lock()
		n.likelyOffline = true
		n.mu.Unlock()
		n.recompute()
	})
	return func() {
		stopAdded()
		stopDeleted()
		stopUnresponsive()
		cancel()
	}
}

// hasAnyAddress reports whether the peer has anything to try: a session,
// an operational address or an address of its operational service.
// Without one no establishment runs, so the establishment-unresponsive
// signal that marks the peer likely offline never fires. Mirrors matter.js
// NetworkClient.ts:541-546 (hasAnyAddress) at effbe2151.
func hasAnyAddress(p *peer.Peer) bool {
	if len(p.Sessions()) > 0 || p.Descriptor().OperationalAddress != nil {
		return true
	}
	svc := p.Service()
	return svc != nil && len(svc.Addresses()) > 0
}

// recompute sets the connection state from the liveness signals —
// NetworkClient.#recomputeConnectionState (NetworkClient.ts:374-398 at
// effbe2151): an active subscription with a session of the peer is
// Connected (:383-385), a disabled or stopped node Disconnected
// (:386-389), the latch or a peer without any address to try
// WaitingForDeviceDiscovery (:390-392), anything else Reconnecting; a
// transition calls ConnectionStateChanged (ClientNodeLifecycle.ts:101-107).
//
// Invariant: recompute never runs on the discovery cache's loop goroutine.
// hasAnyAddress reads the service's addresses through the loop
// (discovery.Service.Addresses, a loop call that is not re-entrant), so a
// recompute from inside a loop callback would deadlock; the callers are
// the peer's observers, the service's Changes channel drained on a
// goroutine of its own, and the node's own lifecycle and subscription
// paths.
func (n *Node) recompute() {
	p := n.peer()
	noAddress := p != nil && !hasAnyAddress(p)
	n.mu.Lock()
	active := n.sub != nil && n.sub.Active()
	hasSession := p == nil || len(p.Sessions()) > 0
	st := connectionStateFor(active, hasSession, n.settings.disabled || !n.started, n.likelyOffline || noAddress)
	if st == Connected || st == Disconnected {
		n.likelyOffline = false
	}
	changed := st != n.connState
	n.connState = st
	if changed {
		n.pendingStates = append(n.pendingStates, st)
	}
	if n.draining || len(n.pendingStates) == 0 {
		n.mu.Unlock()
		return
	}
	n.draining = true
	n.mu.Unlock()
	// Deliver the queued transitions in order, mu released around each
	// hook; a transition that arrives meanwhile — from another goroutine or
	// from the hook itself — joins the queue and is delivered here.
	for {
		n.mu.Lock()
		if len(n.pendingStates) == 0 {
			n.draining = false
			n.mu.Unlock()
			return
		}
		next := n.pendingStates[0]
		n.pendingStates = n.pendingStates[1:]
		n.mu.Unlock()
		fire(n.values(), n, "connection_state_changed", &n.on.connectionStateChanged, &n.all.connectionStateChanged, next)
	}
}

// connectionStateFor is the decision of NetworkClient.ts:383-396 at
// effbe2151; waiting is the latch or a peer without any address.
func connectionStateFor(active, hasSession, offline, waiting bool) ConnectionState {
	switch {
	case active && hasSession:
		return Connected
	case offline:
		return Disconnected
	case waiting:
		return WaitingForDeviceDiscovery
	}
	return Reconnecting
}

// deliverEvent hands an event to the Event hook — ClientEventEmitter
// (node/client/ClientEventEmitter.ts:41-91): dropped while the node closes
// (:47-53); decoded through the event's definition; an unknown cluster or
// event noted once (:156-175) and delivered raw; the event cursor raised
// and persisted (:70-76).
func (n *Node) deliverEvent(ctx context.Context, e *EventData) {
	n.mu.RLock()
	closing := n.closing
	n.mu.RUnlock()
	path := e.Path
	if closing {
		n.log.Debug("matter.controller.client.event_ignored", slog.Uint64("cluster", uint64(path.Cluster)), slog.Uint64("event", uint64(path.Event)))
		return
	}
	var value any
	if e.HasValue {
		value = e.Value
	}
	def := spec.Lookup(path.Cluster)
	var ev *spec.Event
	if def != nil {
		ev = def.Event(path.Event)
	}
	switch {
	case def == nil:
		n.noteUnknown(path.Cluster, 0, false)
	case ev == nil:
		n.noteUnknown(path.Cluster, path.Event, true)
	case e.HasValue && ev.Decode != nil:
		if v, err := ev.Decode(e.Value); err == nil {
			value = v
		} else {
			n.log.Warn("matter.controller.client.event_undecodable", slog.Uint64("cluster", uint64(path.Cluster)), slog.Uint64("event", uint64(path.Event)), slog.Any("err", err))
		}
	}
	rec := RecordedEvent{EventData: *e, Decoded: value}
	n.events.record(rec)
	// The registry's own reactions run before the observers (D6 of brief
	// AL).
	if r := n.owner; r != nil {
		r.onEvent(n, path.Endpoint, path.Cluster, path.Event, value, n.deliveryLive.Load()) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	}
	fire(ctx, n, "event", &n.on.event, &n.all.event, rec)
	n.mu.Lock()
	if e.Number > n.settings.maxEventNumber {
		n.settings.maxEventNumber = e.Number
		n.warnUnsaved(n.saveSettingsLocked()) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	}
	n.mu.Unlock()
}

// maxUnknownWarned bounds the unknown clusters and events a node logs:
// the set of those already logged holds at most this many, then one line
// says further ones of the node are not logged and nothing more is
// recorded. A module rule (review II, R2-P6-bound-2357, owner decision
// 223; Fable fact note fable-6b-w2 G1): matter.js's set has no bound
// (packages/node/src/node/client/ClientEventEmitter.ts:38, :145-147,
// :155-157 at effbe2151), and a peer that reports events under ever new
// ids grew it for the node's life, charged to no quota. Event handling
// is not touched, only the logging.
const maxUnknownWarned = 256

// noteUnknown logs an unknown cluster, or an unknown event of a cluster,
// once (ClientEventEmitter.ts:138-156), up to maxUnknownWarned of them.
func (n *Node) noteUnknown(cluster datatype.ClusterID, event datatype.EventID, isEvent bool) {
	key := [2]uint64{uint64(cluster), 1 << 32}
	if isEvent {
		key[1] = uint64(event)
	}
	n.mu.Lock()
	seen := n.warned[key]
	full := !seen && len(n.warned) >= maxUnknownWarned
	if !seen && !full {
		n.warned[key] = true
	}
	first := full && !n.warnedFull
	if full {
		n.warnedFull = true
	}
	n.mu.Unlock()
	if full {
		if first {
			n.log.Info("matter.controller.client.unknown_not_logged", slog.Int("max", maxUnknownWarned),
				slog.String("reason", "the node reported more unknown clusters and events than are logged; further unknown events of the node are not logged"))
		}
		return
	}
	if seen {
		return
	}
	if isEvent {
		n.log.Info("matter.controller.client.unknown_event", slog.Uint64("cluster", uint64(cluster)), slog.Uint64("event", uint64(event)))
		return
	}
	n.log.Info("matter.controller.client.unknown_cluster_events", slog.Uint64("cluster", uint64(cluster)))
}

// evaluateSeeded marks the node seeded once its structure is known.
// Mirrors matter.js packages/node/src/node/client/Peers.ts:778-816
// (#evaluateSeeded at effbe2151): BasicInformation is present and every
// endpoint the root's reported PartsList names (the valid endpoint
// numbers) is installed — an empty PartsList is a node of its root only;
// a node whose PartsList was not reported needs an endpoint beyond the
// root. A root-only node whose reported DeviceTypeList names nothing but
// Root Node is logged as offering no function beyond node management
// (:805-815).
func (n *Node) evaluateSeeded(ctx context.Context) {
	n.mu.Lock()
	if n.seeded || n.s.root == nil || readyCluster(n.s.root, basicinformation.ClusterID) == nil {
		n.mu.Unlock()
		return
	}
	var desc *Cluster
	if c := n.s.root.clusters[descriptor.ClusterID]; c != nil && c.cache != nil {
		desc = c
	}
	parts, partsReported := reportedParts(desc)
	if partsReported {
		for _, no := range parts {
			if ep := n.s.endpoints[datatype.EndpointNumber(no)]; ep == nil || !ep.installed {
				n.mu.Unlock()
				return
			}
		}
	} else {
		installed := 0
		for _, ep := range n.s.endpoints {
			if ep.installed {
				installed++
			}
		}
		if installed <= 1 {
			n.mu.Unlock()
			return
		}
	}
	n.seeded = true
	rootOnly := partsReported && len(parts) == 0 && rootDeviceTypesOnly(desc)
	n.mu.Unlock()
	if rootOnly {
		n.log.Warn("matter.controller.client.root_only",
			slog.String("node", n.cfg.ID),
			slog.String("reason", "has no endpoint besides its root and no device type besides Root Node, so it offers no function beyond node management"))
	}
	fire(ctx, n, "seeded", &n.on.seeded, &n.all.seeded, struct{}{})
}

// reportedParts is the root Descriptor's PartsList, its valid endpoint
// numbers (0 to 0xFFFE, EndpointNumber.isValid), and whether the peer
// reported it.
func reportedParts(desc *Cluster) ([]uint16, bool) {
	if desc == nil {
		return nil, false
	}
	v, ok := desc.cache.values[descriptor.AttrPartsList]
	if !ok || !v.El.IsContainer {
		return nil, false
	}
	var out []uint16
	for _, c := range v.Children {
		if c.El.Type >= tlv.TypeUnsignedInt1 && c.El.Type <= tlv.TypeUnsignedInt8 && c.El.Uint <= 0xFFFE {
			out = append(out, uint16(c.El.Uint))
		}
	}
	return out, true
}

// rootDeviceTypesOnly: the root Descriptor reported its DeviceTypeList and
// every entry is Root Node (an empty list included).
func rootDeviceTypesOnly(desc *Cluster) bool {
	v, ok := desc.cache.values[descriptor.AttrDeviceTypeList]
	if !ok || !v.El.IsContainer {
		return false
	}
	for _, e := range v.Children {
		for _, f := range e.Children {
			if f.El.Tag == tlv.ContextTag(0) && f.El.Uint != uint64(rootNodeDeviceType) {
				return false
			}
		}
	}
	return true
}

// Seeded reports whether the node's structure is known ([Node.OnSeeded];
// ClientNodeLifecycle.ts:51-57).
func (n *Node) Seeded() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.seeded
}

// icdSustainHooks gives the default subscription the ICD branches of the
// sustained subscription (ClientNodeInteraction.ts:174, :178).
func (n *Node) icdSustainHooks(req *SubscribeRequest) {
	if n.icd != nil {
		req.Wakefulness = n.icd.Wakefulness
		req.PeerFed = n.icd.peerFed
	}
}
