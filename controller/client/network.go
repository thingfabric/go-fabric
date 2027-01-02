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

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/interactionseam"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// defaultRequest is the default subscription — every attribute, every
// event urgent, fabric-filtered, replacing our other subscriptions —
// narrowed by the stored options (the options branch of
// NetworkClient.#defaultSubscribe, NetworkClient.ts:265-271 at 2fc8945be).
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

// endDefaultSubscription closes the default subscription and announces its
// end when its start had been announced: one that closes before its adoption
// ends without a word, whatever its ActiveChanged latched. Mirrors matter.js
// NetworkClient.#endDefaultSubscription
// (packages/node/src/behavior/system/network/NetworkClient.ts:243-252 at
// 2fc8945be).
//
// only, when not nil, is the subscription to end: another one that took its
// place meanwhile stays.
func (n *Node) endDefaultSubscription(ctx context.Context, only *defaultSub) {
	n.mu.Lock()
	if only != nil && n.defaultSub != only {
		n.mu.Unlock()
		return
	}
	s := n.takeDefaultSubLocked(ctx)
	n.mu.Unlock()
	n.statuses.Deliver(false)
	if s != nil {
		s.Close()
	}
}

// defaultSub is one default subscription, from before it is established
// until it ends; the pointer is its identity: a callback compares its own
// with the node's and does nothing once they differ. The node's mu guards
// the fields.
type defaultSub struct {
	// sub is nil until the subscription is adopted.
	sub *Subscription
	// active is the last value of its ActiveChanged: what the observers
	// were told once it is adopted, and what adoption tells them before
	// that.
	active bool
}

// takeDefaultSubLocked ends the node's default subscription for the node
// and returns it for the caller to close, nil when none was adopted. One
// reported subscribed is announced not subscribed; the caller delivers
// statuses once it released n.mu, which it holds here.
func (n *Node) takeDefaultSubLocked(ctx context.Context) *Subscription {
	d := n.defaultSub
	n.defaultSub = nil
	if d == nil || d.sub == nil {
		return nil
	}
	if d.active {
		n.announceStatusLocked(ctx, false, nil)
	}
	return d.sub
}

// adoptedLocked is the adopted default subscription, nil for none. The
// caller holds n.mu.
func (n *Node) adoptedLocked() *Subscription {
	if n.defaultSub == nil {
		return nil
	}
	return n.defaultSub.sub
}

// announceStatusLocked queues the announcement of a status; the caller
// holds n.mu, under which the status changed, and delivers after it.
func (n *Node) announceStatusLocked(ctx context.Context, active bool, d *defaultSub) {
	n.statuses.Add(func() { n.announceSubscriptionStatus(ctx, active, d) })
}

// tellStatuses delivers the queued announcements; told is closed when they
// have been told, by this goroutine or by the one that was telling others.
func (n *Node) tellStatuses() (told <-chan struct{}) {
	done := make(chan struct{})
	n.statuses.Add(func() { close(done) })
	n.statuses.Deliver(false)
	return done
}

// syncAutoSubscribe is NetworkClient.#syncAutoSubscribe with the node's
// autoSubscribe, serialised with the other reactions (subSync, the
// subscriptionChanges queue, NetworkClient.ts:114-116 at 2fc8945be).
func (n *Node) syncAutoSubscribe(ctx context.Context) error {
	n.subSync.Lock()
	defer n.subSync.Unlock()
	return n.syncToSettings(ctx)
}

// syncToSettings brings the default subscription to what the node's settings
// ask for (desiredState, NetworkClient.ts:131 at 2fc8945be). The caller holds
// subSync.
func (n *Node) syncToSettings(ctx context.Context) error {
	n.mu.RLock()
	desired := n.settings.autoSubscribe && !n.settings.disabled
	n.mu.RUnlock()
	return n.syncSubscription(ctx, desired)
}

// syncSubscription is NetworkClient.#syncAutoSubscribe
// (NetworkClient.ts:131-238 at 2fc8945be): a newly commissioned node reads
// the default subscription's paths once (NetworkClient.ts:143-153, unless
// NoInitialRead); then, when a subscription is desired and none is held, the default
// subscription is established, sustained, with the event minimum past the
// highest event seen and a bootstrap read unless the initial read ran
// (NetworkClient.ts:164-206); when none is desired the held one ends
// (NetworkClient.ts:159-162). The caller holds subSync.
func (n *Node) syncSubscription(ctx context.Context, desired bool) error {
	n.mu.Lock()
	newly := n.newlyCommissioned
	if n.noInitialRead {
		n.newlyCommissioned = false
	}
	req := n.defaultRequest()
	held := n.defaultSub != nil
	n.mu.Unlock()
	didRead := false
	if newly && !n.noInitialRead {
		// The newly-commissioned read emits its events and raises the
		// cursor (NetworkClient.ts:304-308, emitEvents: true). The flag is
		// cleared once the read succeeded: a read that failed is made
		// again, as that read, by the next sync (SetAutoSubscribe,
		// SetDefaultSubscription, or Stop and Start). A failed read applied
		// nothing, so its events and cursor are not ahead. While the flag
		// stands a sync toward off reads first too, so it fails as long as
		// the peer does not answer; Stop, then the change, is the way out. A module rule: matter.js clears the flag before
		// its read (packages/node/src/behavior/system/network/NetworkClient.ts:147-150 at 2fc8945be). The caller holds
		// subSync, so no other sync runs meanwhile.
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
		n.endDefaultSubscription(ctx, nil) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		return nil
	}
	return n.establishDefaultSubscription(ctx, req, didRead)
}

// subscribeWithoutFirstRead gives a node whose first read after a commissioning
// failed its default subscription all the same, so that it comes up by itself as
// any node does whose device is off: the subscription is sustained, and reads
// before its first attempt ([Node.bootstrapRead]). A node that is not started,
// has no default subscription or did not fail in that read stays as it is; where
// AutoSubscribe is off the read is left to the next sync.
func (n *Node) subscribeWithoutFirstRead(ctx context.Context) error {
	n.subSync.Lock()
	defer n.subSync.Unlock()
	n.mu.Lock()
	open := n.started && !n.closing && n.newlyCommissioned && n.defaultSub == nil && n.settings.autoSubscribe && !n.settings.disabled
	if open {
		n.newlyCommissioned = false
	}
	req := n.defaultRequest()
	n.mu.Unlock()
	if !open {
		return nil
	}
	return n.establishDefaultSubscription(ctx, req, false)
}

// SetDefaultSubscription replaces the node's default subscription and
// persists it with the node's settings; nil is the default (every
// attribute, every event urgent, fabric filtered). The held default
// subscription ends, the cache adopts the new request's fabric filter
// ([Node.adoptDefaultFabricFilter]) and, when the node is started and
// keeps a default subscription, the new one is established — matter.js
// NetworkClient.#handleDefaultSubscriptionChange
// (packages/node/src/behavior/system/network/NetworkClient.ts:118-129 at
// 2fc8945be), a reaction to the defaultSubscription state that runs one at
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
// 2fc8945be); the uniform error contract is this method's own.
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
	w := n.saveSettingsLocked()
	started := n.started && !n.closing
	n.mu.Unlock()
	// notReplaced puts the previous request back: the one whose filter the
	// cache still has is the node's again, so a later start or change
	// adopts from a state that agrees with itself.
	notReplaced := func(err error) error {
		n.mu.Lock()
		n.settings.defaultSubscription = before
		w := n.saveSettingsLocked()
		n.mu.Unlock()
		n.recompute() //nolint:contextcheck // connection state is derived: its observers get the node's values, not this caller's ctx
		bound, cancel := n.storeBound(ctx)
		defer cancel()
		return errors.Join(err, n.settingsSaved(bound, w))
	}
	if err := n.settingsSaved(ctx, w); err != nil {
		return notReplaced(err)
	}
	if started {
		if err := n.syncSubscription(ctx, false); err != nil {
			return notReplaced(err)
		}
	}
	if err := n.adoptDefaultFabricFilter(ctx); err != nil {
		return notReplaced(err)
	}
	if !started {
		return nil
	}
	err := n.syncToSettings(ctx)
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

// adoptDefaultFabricFilter switches the cache to the default subscription's
// fabric filter before that subscription starts. A store that refuses the
// switch does not keep the node from starting: the cache then passes over
// what the subscription reports, and the next start or the next
// SetDefaultSubscription tries again. It is logged as an error; as a warning
// when the cache had that filter and only the record failed. Mirrors
// matter.js NetworkClient.#adoptFabricFilter
// (packages/node/src/behavior/system/network/NetworkClient.ts:280-298 at
// 2fc8945be). The caller holds subSync.
//
// Its error is ctx's and nothing else: ctx ended while the node's report jobs
// were still queued, the adoption did not begin, and the caller answers with
// it — a storage failure is logged here and is no error of the caller's, so
// the two are never taken for each other.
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

// adoptFabricFilter records filtered as the cache's fabric filter. Under
// another filter than before, the cached fabric-scoped values may be another
// view of the same data version, so the versions of all clusters are
// forgotten, here and in the store, and the peer sends the clusters again;
// the values stay readable until then. The first filter ever recorded forgets
// nothing. The record is written behind the forgotten versions: when a write
// fails the old filter stands, and a later call does it all again.
// Interactions that began before the change belong to an older epoch and
// leave no version. One call runs at a time. Mirrors matter.js
// ClientStructure.adoptFabricFilter
// (packages/node/src/node/client/ClientStructure.ts:371-404 at 2fc8945be).
//
// The drain it starts with ends with ctx, and it is the adoption's first
// step: when ctx ends while jobs are still queued (a hook that blocks), begun
// is false, err is ctx's and nothing was adopted — no version forgotten, no
// filter recorded, no epoch started. With begun true err is the store's. The
// callers (Start, SetDefaultSubscription) tell the two apart by begun, never
// by the error's value.
func (n *Node) adoptFabricFilter(ctx context.Context, filtered bool) (begun bool, err error) {
	n.adoptMu.Lock()
	defer n.adoptMu.Unlock()
	// The deferred report writes and a flush in hand land before a
	// version is forgotten (DatasourceCache.ts:331-332).
	if err := n.jobs.waitContext(ctx); err != nil {
		return false, err
	}
	bound, cancel := n.storeBound(ctx)
	defer cancel()
	return true, n.adoptFabricFilterDrained(bound, filtered)
}

// adoptFabricFilterDrained is adoptFabricFilter past its drain. The
// caller holds adoptMu. What a store that did not answer within ctx still
// takes is in effect from then on.
func (n *Node) adoptFabricFilterDrained(ctx context.Context, filtered bool) error {
	n.mu.Lock()
	s := n.s
	recorded := s.recordedFabricFiltered
	if n.erased || recorded != nil && *recorded == filtered {
		n.mu.Unlock()
		return nil
	}
	var forgets []*storeWrite
	switch {
	case recorded == nil && s.cacheFabricFiltered() != filtered:
		s.epoch = &epoch{trusted: true}
	case recorded != nil:
		s.epoch = &epoch{trusted: false}
		for _, epNo := range slices.Sorted(maps.Keys(s.endpoints)) {
			ep := s.endpoints[epNo]
			for _, id := range slices.Sorted(maps.Keys(ep.clusters)) {
				// A version this cache does not know may be in the store all
				// the same.
				if c := ep.clusters[id]; c.cache != nil {
					forgets = append(forgets, c.cache.forgetVersion())
				}
			}
		}
	}
	w := n.recordCacheFabricFilteredLocked(filtered, forgets)
	n.mu.Unlock()
	return w.wait(ctx)
}

// recordCacheFabricFilteredLocked adds the write that records the cache's
// fabric filter — ClientNodeStore.recordCacheFabricFiltered
// (packages/node/src/storage/client/ClientNodeStore.ts:88-97 at 2fc8945be),
// in the settings' entry — unless one of the forgets added before it
// failed. Once it ended the filter is the cache's, or stays the old one, and
// a new epoch begins. The caller holds n.mu.
func (n *Node) recordCacheFabricFilteredLocked(filtered bool, forgets []*storeWrite) *storeWrite {
	s := n.s
	return n.persist.writes.add(func(io context.Context) error {
		err := n.writeCacheFabricFiltered(io, filtered, forgets)
		n.mu.Lock()
		defer n.mu.Unlock()
		if err == nil {
			s.recordedFabricFiltered = &filtered
		}
		if !s.epoch.trusted {
			s.epoch = &epoch{trusted: true}
		}
		return err
	})
}

func (n *Node) writeCacheFabricFiltered(io context.Context, filtered bool, forgets []*storeWrite) error {
	for _, f := range forgets {
		if f != nil && f.err != nil {
			return f.err
		}
	}
	e := tlv.NewEncoder()
	e.PutBool(tlv.AnonymousTag(), filtered)
	b, err := e.Bytes()
	if err != nil {
		return err
	}
	return n.store.SaveEntries(io, n.cfg.ID, map[store.SettingKey]entryFields{entrySettings: {settingCacheFabricFiltered: b}})
}

// establishDefaultSubscription establishes the default subscription of
// req, sustained, and adopts it while it is still current — the tail of
// NetworkClient.#syncAutoSubscribe (NetworkClient.ts:131-238 at 2fc8945be).
func (n *Node) establishDefaultSubscription(ctx context.Context, req SubscribeRequest, didRead bool) error {
	sreq := req
	sustain := &interaction.SustainOptions{}
	if req.Sustain != nil {
		*sustain = *req.Sustain
	}
	sreq.Sustain = sustain
	n.mu.RLock()
	sreq.EventFilters = []EventMinimumNumber{{EventMin: n.settings.nextEventMin()}}
	n.mu.RUnlock()
	// Mirrors matter.js NetworkClient.ts:164-173: the default subscription
	// emits events (and raises the cursor) only while it is current.
	d := &defaultSub{}
	isCurrent := func() bool {
		n.mu.RLock()
		defer n.mu.RUnlock()
		return n.defaultSub == d
	}
	part := n.icdSustainPart()
	if !didRead {
		part.BootstrapRead = func(ctx context.Context) error { return n.bootstrapRead(ctx, req, isCurrent()) }
	}
	// Once d is not the node's any more, its callbacks do nothing
	// (NetworkClient.ts:164-237 at 2fc8945be).
	alive := func(ctx context.Context) {
		if !isCurrent() {
			return
		}
		n.noteICDActive()
		n.queueAlive(ctx, d, true)
	}
	sreq.Updated = func(ctx context.Context, _ *Report) error { alive(ctx); return nil }
	sreq.KeepaliveReceived = alive
	sreq.Closed = func(ctx context.Context) { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		n.endDefaultSubscription(ctx, d)
	}
	// The status is announced only for the adopted subscription, and only
	// while it is current: matter.js observes `active` once
	// activeSubscription is set (NetworkClient.ts:225-228 at 2fc8945be).
	// Before adoption the value is kept for adoptDefaultSubscription, not
	// dropped: here the subscription's loop runs on its own goroutine and
	// can go active before adoption. Repeats of true are announced, as the
	// subscription's mode-flip re-announce needs (setActive).
	sustain.ActiveChanged = func(ctx context.Context, active bool) { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		n.mu.Lock()
		if n.defaultSub == d {
			d.active = active
			if d.sub != nil {
				n.announceStatusLocked(ctx, active, d)
			}
		}
		n.mu.Unlock()
		n.statuses.Deliver(false)
	}
	// A Stop (or Close) that ran during the initial read leaves the node
	// stopped: no default subscription is established on it. The check after
	// the read is this module's own; matter.js's #syncAutoSubscribe looks at
	// the node's runtime once, before the read (NetworkClient.ts:131-134 at
	// 2fc8945be).
	n.mu.Lock()
	if !n.started || n.closing {
		n.mu.Unlock()
		return nil
	}
	n.defaultSub = d
	n.mu.Unlock()
	s, err := n.subscribe(interactionseam.WithNode(ctx, part), sreq, isCurrent)
	if err != nil {
		// Never adopted, so there is nothing to announce.
		n.mu.Lock()
		if n.defaultSub == d {
			n.defaultSub = nil
		}
		n.mu.Unlock()
		return err
	}
	// A Stop or a replacement took d away during the establishment: nobody
	// would close s later (NetworkClient.ts:219-223 at 2fc8945be).
	if !n.adoptDefaultSubscription(s, d) { //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
		s.Close()
	}
	return nil
}

// announceSubscriptionStatus is subscriptionStatusChanged with its
// reactions (NetworkClient.ts:226-235): the status hook, the ICD client,
// and on going live the alive hook of d's subscription and a flush of
// the cache.
func (n *Node) announceSubscriptionStatus(ctx context.Context, active bool, d *defaultSub) {
	fire(ctx, n, "subscription_status_changed", &n.on.subscriptionStatusChanged, &n.all.subscriptionStatusChanged, active)
	if n.icd != nil {
		n.icd.onSubscriptionActive(active) //nolint:contextcheck // the ICD client works under its own lifetime, not this report's
	}
	if active {
		// matter.js goes live only once the priming report's updated has
		// drained (ClientInteraction.ts:1198-1199, SustainedSubscription.ts:224,
		// :282 at 2fc8945be), and emits alive after that, unconditionally
		// (NetworkClient.ts:226-236 at 2fc8945be); here the priming report's
		// hooks may still be queued, so the alive queues behind them. It
		// needs no subscription id, and it is the only alive of a
		// subscription going live: the priming report's was dropped when it
		// was queued (see queueAlive).
		n.queueAlive(ctx, d, false)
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
// packages/node/src/node/client/ClientStructure.ts:496-511 at 2fc8945be),
// so a consumer's batch end follows every change and event of the batch.
// Called inline, it ran before the report's EndpointInstalled and Event
// hooks, and the camera service's sweep missed an endpoint the batch added. A
// keepalive's alive queues behind the reports before it.
//
// matter.js gates a report's alive on the subscription id
// (NetworkClient.ts:179-191 at 2fc8945be), and the id is assigned only after
// the priming report's updated returned (ClientInteraction.ts:1099 before
// :1102, SustainedSubscription.ts:224 before :226 at 2fc8945be): the
// priming report emits no alive, and a subscription going live emits
// exactly one, the going-live one. Here the report's hooks drain later, on
// the job queue, by when the SubscribeResponse has usually set the id, so
// a report's alive (needID) is decided by the id when it is queued — while
// the report's Updated runs, before the SubscribeResponse is read — not
// when its job runs. The job still asks whether d's subscription is
// the node's, so a subscription ended meanwhile (Stop, a replacement)
// emits no alive for its successor.
func (n *Node) queueAlive(ctx context.Context, d *defaultSub, needID bool) {
	if needID {
		n.mu.RLock()
		s := n.adoptedLocked()
		n.mu.RUnlock()
		if s == nil || s.ID() == interaction.NoSubscription {
			return
		}
	}
	n.jobs.enqueue(func() {
		n.mu.RLock()
		current := n.defaultSub == d
		n.mu.RUnlock()
		if !current {
			return
		}
		// The registry's own reaction runs before the observers: the fabric
		// label it reconciles once per start and label (label.go).
		if r := n.owner; r != nil && r.latchLabel(n) {
			r.goWork(func() { r.reconcileLabel(n) })
		}
		fire(ctx, n, "subscription_alive", &n.on.subscriptionAlive, &n.all.subscriptionAlive, struct{}{})
	})
}

// adoptDefaultSubscription makes s the subscription of d and announces it
// active when it went active before that. It adopts s only while d is
// current, and reports whether it did.
//
// The announcement at adoption is not matter.js's: matter.js announces
// only through the `active` observer it adds after adoption, which does
// not replay the current value, and its subscription cannot go live
// before that observer is added (the exchange completes only after the
// adoption's continuation ran). Here the subscription's loop starts on
// its own goroutine and can go active before d names it; announcing the
// kept value at adoption restores matter.js's observable order — adopted,
// then status true, then alive. The value is taken in the n.mu section that
// adopts, so each ActiveChanged is either announced here or by the hook.
// announceSubscriptionStatus also gives the ICD client the edge it may
// have missed while SubscriptionActive read false.
func (n *Node) adoptDefaultSubscription(s *Subscription, d *defaultSub) bool {
	n.mu.Lock()
	if n.defaultSub != d {
		n.mu.Unlock()
		return false
	}
	d.sub = s
	if d.active {
		n.announceStatusLocked(n.values(), true, d)
	}
	n.mu.Unlock()
	n.statuses.Deliver(false)
	return true
}

// bootstrapRead is the read a sustained default subscription performs
// before its first attempt — SustainedSubscription.ts:209-223 reading the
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
	s, sentIn := n.s, n.s.epoch
	n.mu.RUnlock()
	ia, err := n.interaction()
	if err != nil {
		return err
	}
	in := n.beginRead(s, sentIn)
	defer n.endRead(in)
	rep, err := ia.Read(ctx, r)
	if err != nil {
		return err
	}
	n.applyIn(n.values(), sc, rep, emitEvents, in) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	return nil
}

// SubscriptionActive reports whether the default subscription holds an
// established subscription (NetworkClient.ts:362-367 at 2fc8945be).
func (n *Node) SubscriptionActive() bool {
	n.mu.RLock()
	s := n.adoptedLocked()
	n.mu.RUnlock()
	return s != nil && s.Active()
}

// observePeer binds the peer's signals (NetworkClient.ts:85-88 at
// 2fc8945be): an unresponsive establishment and a missed Check-In of a
// registered ICD (checkInMissed, :100-107) set the likely-offline latch
// (:404-407), a new session clears it (:414-417), a deleted session and a
// change of the peer's operational service recompute the connection state —
// the service's addresses decide whether the peer has any address to try
// (#recomputeConnectionState, :87-88; hasAnyAddress(), :390-392). A node has its
// ICD client before it starts, so the missed Check-In is bound for each;
// matter.js binds it when the node starts with IcdClient installed (:101-106).
// Every message of the peer tells the ICD client that it is awake, as
// matter.js's session does (notifyActivity,
// packages/protocol/src/session/NodeSession.ts:374-378
// at 2fc8945be), and so does a new session, which the peer answered for
// (BD-Matter-SustainedSubscription-AwaitBounded).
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
		n.sessionsAdded.Add(1)
		n.mu.Lock()
		n.likelyOffline = false
		n.mu.Unlock()
		if n.icd != nil {
			n.icd.heard()
		}
		n.recompute()
	})
	stopHeard := func() {}
	if n.icd != nil {
		stopHeard = p.OnHeard(n.icd.heard)
	}
	stopDeleted := p.OnSessionDeleted(func(*exchange.Session) { n.recompute() })
	stopUnresponsive := p.OnEstablishmentUnresponsive(func() {
		n.mu.Lock()
		n.likelyOffline = true
		n.mu.Unlock()
		n.recompute()
	})
	stopMissed := n.observeCheckInMissed(ctx)
	return func() {
		stopAdded()
		stopHeard()
		stopDeleted()
		stopUnresponsive()
		stopMissed()
		cancel()
	}
}

// observeCheckInMissed binds the missed Check-In of the node's ICD client for
// the time run lasts.
//
// The reaction has a goroutine of its own and takes n.mu there only: a
// Check-In can be found missed while the ICD client commits a registration
// (ICDClient.feed), under a lock that is never waited for by a holder of n.mu
// or by a ConnectionStateChanged hook this way. matter.js runs the reaction at
// once, so what happened after the miss counts more: a session added since then
// has cleared the latch, and one that ended with run belongs to the node before
// its Stop. A session that was there before the miss does not: the peer kept
// silent on it.
func (n *Node) observeCheckInMissed(run context.Context) (stop func()) {
	if n.icd == nil {
		return func() {}
	}
	return n.icd.OnCheckInMissed(func(context.Context) {
		added := n.sessionsAdded.Load()
		go n.checkInMissed(run, added)
	})
}

// checkInMissed sets the likely-offline latch for a Check-In missed when the
// peer had been given added sessions, during run.
func (n *Node) checkInMissed(run context.Context, added uint64) {
	n.mu.Lock()
	if run.Err() == nil && n.started && n.sessionsAdded.Load() == added {
		n.likelyOffline = true
	}
	n.mu.Unlock()
	n.recompute() //nolint:contextcheck // connection state is derived: its observers get the node's values, not the run's ctx
}

// hasAnyAddress reports whether the peer has anything to try: a session,
// an operational address or an address of its operational service.
// Without one no establishment runs, so the establishment-unresponsive
// signal that marks the peer likely offline never fires. Mirrors matter.js
// NetworkClient.ts:541-546 (hasAnyAddress) at 2fc8945be.
func hasAnyAddress(p *peer.Peer) bool {
	if len(p.Sessions()) > 0 || p.Descriptor().OperationalAddress != nil {
		return true
	}
	svc := p.Service()
	return svc != nil && len(svc.Addresses()) > 0
}

// recompute sets the connection state from the liveness signals —
// NetworkClient.#recomputeConnectionState (NetworkClient.ts:374-398 at
// 2fc8945be): an active subscription with a session of the peer is
// Connected (:382-384), a disabled or stopped node Disconnected
// (:385-389), the latch or a peer without any address to try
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
	s := n.adoptedLocked()
	active := s != nil && s.Active()
	hasSession := p == nil || len(p.Sessions()) > 0
	st := connectionStateFor(active, hasSession, n.settings.disabled || !n.started, n.likelyOffline || noAddress)
	if st == Connected || st == Disconnected {
		n.likelyOffline = false
	}
	was := n.connState
	changed := st != was
	n.connState = st
	report := func(st ConnectionState) {
		n.states.Add(func() {
			fire(n.values(), n, "connection_state_changed", &n.on.connectionStateChanged, &n.all.connectionStateChanged, st)
		})
	}
	// A new session takes the node out of WaitingForDeviceDiscovery before a
	// subscription can be active on it. The subscription may be active by the
	// time the session's signal gets here, so the step in between is reported
	// from the transition, not from what this call happens to see.
	if was == WaitingForDeviceDiscovery && st == Connected {
		report(Reconnecting)
	}
	if changed {
		report(st)
	}
	n.mu.Unlock()
	n.states.Deliver(false)
}

// connectionStateFor is the decision of NetworkClient.ts:382-396 at
// 2fc8945be; waiting is the latch or a peer without any address.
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

// deliverEvent hands an event to the Event hook and raises the cursor to its
// number, which it reports for [Node.deliver] to store; a closing node drops
// it. A known event is decoded, any other
// delivered raw and logged once ([Node.noteUnknown]). Mirrors matter.js
// packages/node/src/node/client/ClientEventEmitter.ts:40-75 at 2fc8945be,
// which ignores an event it does not know (:46-54, :143-159).
// BD-Matter-ClientNode-UnknownEventsDelivered.
func (n *Node) deliverEvent(ctx context.Context, e *EventData, live bool) (raised bool) {
	n.mu.RLock()
	closing, version := n.closing, n.s.version
	n.mu.RUnlock()
	path := e.Path
	if closing {
		n.log.Debug("matter.controller.client.event_ignored", slog.Uint64("cluster", uint64(path.Cluster)), slog.Uint64("event", uint64(path.Event)))
		return false
	}
	var value any
	if e.HasValue {
		value = e.Value
	}
	def := spec.DefinitionsOf(version).Cluster(path.Cluster)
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
	rec := RecordedEvent{EventData: *e, Decoded: value, live: live}
	n.events.record(rec)
	// The registry's own reactions run before the observers.
	if r := n.owner; r != nil {
		r.onEvent(n, path.Endpoint, path.Cluster, path.Event, value, live) //nolint:contextcheck // the node's own store write runs under its storeIO: a cancelled caller must not cut it off
	}
	fire(ctx, n, "event", &n.on.event, &n.all.event, rec)
	n.mu.Lock()
	defer n.mu.Unlock()
	if e.Number <= n.settings.maxEventNumber {
		return false
	}
	n.settings.maxEventNumber = e.Number
	return true
}

// saveEventCursor stores the cursor the events of a report raised, once for
// all of them, after the observers had them. Mirrors matter.js
// packages/protocol/src/action/client/subscription/SustainedSubscription.ts:339-364
// at 2fc8945be (#deliver, #raiseMaxEventNumber).
func (n *Node) saveEventCursor() {
	n.mu.Lock()
	w := n.saveSettingsLocked()
	n.mu.Unlock()
	n.persist.writes.then(w, n.warnUnsaved)
}

// maxUnknownWarned bounds the unknown clusters and events a node logs:
// the set of those already logged holds at most this many, then one line
// says further ones of the node are not logged and nothing more is
// recorded. A module rule: matter.js's set has no bound
// (packages/node/src/node/client/ClientEventEmitter.ts:38, :145-147,
// :155-157 at 2fc8945be), and a peer that reports events under ever new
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

// evaluateSeeded marks the node seeded when its image holds the root's
// BasicInformation and all the parts the root listed; without a list, as soon
// as there is a second endpoint. It logs a node that turns out to be a root
// and nothing else, a Root Node by its device types. Mirrors matter.js
// Peers.#evaluateSeeded (packages/node/src/node/client/Peers.ts:784-816 at
// 2fc8945be).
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
			slog.String("reason", "a root endpoint of type Root Node is all the node has: there is nothing to operate"))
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

// icdSustainPart is the node's part in the ICD branches of the sustained
// default subscription (ClientNodeInteraction.ts:174, :178).
func (n *Node) icdSustainPart() interactionseam.SustainNode {
	if n.icd == nil {
		return interactionseam.SustainNode{}
	}
	return interactionseam.SustainNode{Wakefulness: n.icd.Wakefulness, PeerFed: n.icd.peerFed}
}
