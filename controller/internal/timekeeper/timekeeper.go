// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/controller/TimeSyncManager.ts (matterjs-server) — pin lifts are followed function by function.

// Package timekeeper decides when a controller gives its nodes the time:
// once after the start, then daily and after a change of the zone's offset,
// when a node connects and when it reports that it has none. What a push
// sends is controller/timesync's.
package timekeeper

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/internal/nodecycle"
	"thingfabric.dev/go-fabric/controller/timesync"
)

// The times of the service, matterjs-server's at 9df552b
// (TimeSyncManager.ts:41-68).
const (
	resyncInterval = 24 * time.Hour
	// The first cycle waits until the controller has connected its nodes.
	startupBase    = 3 * time.Minute
	startupPerNode = 10 * time.Second
	// A cycle brought forward to an offset change runs behind it, when a
	// node may have dropped the entry that ended.
	changeMargin = time.Minute
	// A reconnect says nothing about the node's time.
	reconnectCooldown = 24 * time.Hour
	// A node that reports a time failure asks for the time, and may ask only
	// a few times: this absorbs a burst, no more.
	failureCooldown = time.Minute
	// A cycle and a reconnect do not both push within this.
	recentPush = time.Minute
)

// Config configures a [Keeper] over nodes named by a K. Every field is
// required.
type Config[K comparable] struct {
	Clock  clock.Clock
	Logger *slog.Logger
	// Sync pushes the time to a node, once it is awake.
	Sync func(ctx context.Context, k K) (timesync.Result, error)
	// Connected is whether the node can be reached now.
	Connected func(K) bool
	// Deferred is whether the node is a long-idle-time one.
	Deferred func(K) bool
	// Nodes is how many nodes the controller has.
	Nodes func() int
	// NextChange is the time until the zone's offset changes, false when it
	// does not.
	NextChange func() (time.Duration, bool)
}

// Keeper is the running service. Its methods are safe for concurrent use.
type Keeper[K comparable] struct {
	cfg   Config[K]
	cycle *nodecycle.Cycle[K]
	life  context.Context
	end   context.CancelFunc
	work  sync.WaitGroup

	mu     sync.Mutex
	open   bool // the first cycle has started
	closed bool
	// pushing are the nodes a push runs on. An entry outlives the node's
	// registration: it is its push's.
	pushing map[K]struct{}
	last    map[K]map[trigger]time.Duration
}

// trigger is why a push starts.
type trigger uint8

const (
	anyPush trigger = iota // the stamp of the last push, whatever started it
	reconnect
	failure
	resync
)

// New returns a Keeper without nodes.
func New[K comparable](cfg Config[K]) *Keeper[K] {
	k := &Keeper[K]{cfg: cfg, pushing: map[K]struct{}{}, last: map[K]map[trigger]time.Duration{}}
	k.life, k.end = context.WithCancel(context.Background()) //nolint:gosec // G118: Close calls k.end
	k.cycle = nodecycle.New(nodecycle.Config[K]{
		Clock: cfg.Clock, Logger: cfg.Logger, Interval: resyncInterval,
		First:     func() time.Duration { return startupDelay(cfg.Nodes()) },
		NextDelay: func() time.Duration { return resyncDelay(cfg.NextChange()) },
		Eligible:  func(n K) bool { return cfg.Connected(n) && k.mayPush(n, resync) },
		Deferred:  cfg.Deferred,
		Process: func(ctx context.Context, n K) {
			if k.begin(n, resync) {
				k.push(ctx, n)
			}
		},
		OnStart: func() {
			// Opened here and not at the cycle's end: a node that connects
			// while it runs is not on its list.
			k.mu.Lock()
			k.open = true
			k.mu.Unlock()
		},
	})
	return k
}

// startupDelay is the time to the first cycle (TimeSyncManager.ts:91-93 at
// 9df552b).
func startupDelay(nodes int) time.Duration {
	return startupBase + time.Duration(nodes)*startupPerNode
}

// resyncDelay is the time to the next cycle: a day, or shorter to run just
// after an offset change (TimeSyncManager.ts:100-106 at 9df552b).
func resyncDelay(untilChange time.Duration, ok bool) time.Duration {
	if d := untilChange + changeMargin; ok && d >= changeMargin && d < resyncInterval {
		return d
	}
	return resyncInterval
}

// Register takes a connected node into the service, and pushes to it once
// the first cycle has started; until then that cycle serves it.
func (k *Keeper[K]) Register(n K) {
	k.cycle.Register(n)
	k.trigger(n, reconnect)
}

// Unregister takes a node out, with what was remembered of its pushes.
func (k *Keeper[K]) Unregister(n K) {
	k.cycle.Unregister(n)
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.last, n)
}

// TimeFailure answers a node's report that it has no time.
func (k *Keeper[K]) TimeFailure(n K) { k.trigger(n, failure) }

// Close ends the service and every push, and waits for them.
func (k *Keeper[K]) Close() {
	k.mu.Lock()
	k.closed = true
	k.mu.Unlock()
	k.end()
	k.cycle.Close()
	k.work.Wait()
}

// trigger pushes to a node outside the cycle. Mirrors matterjs-server
// packages/ws-controller/src/controller/TimeSyncManager.ts:237-274 at 9df552b
// (syncNode).
func (k *Keeper[K]) trigger(n K, why trigger) {
	if !k.cycle.Has(n) || !k.cfg.Connected(n) || !k.begin(n, why) {
		return
	}
	go func() {
		defer k.work.Done()
		k.push(k.life, n)
	}()
}

// mayPush is whether a push for why may start now.
func (k *Keeper[K]) mayPush(n K, why trigger) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.mayPushLocked(n, why)
}

func (k *Keeper[K]) mayPushLocked(n K, why trigger) bool {
	if _, busy := k.pushing[n]; busy || k.closed || !k.open {
		return false
	}
	within := func(t trigger, d time.Duration) bool {
		at, ok := k.last[n][t]
		return ok && k.cfg.Clock.Monotonic()-at < d
	}
	switch why {
	case failure:
		// The push of a moment ago did not help.
		return !within(failure, failureCooldown)
	case reconnect:
		return !within(anyPush, recentPush) && !within(reconnect, reconnectCooldown)
	default:
		return !within(anyPush, recentPush)
	}
}

// begin takes the node for a push for why, false when none may start. The
// attempt is what counts, so a push that fails is not repeated at once. A
// trigger's push is counted in work.
func (k *Keeper[K]) begin(n K, why trigger) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.mayPushLocked(n, why) {
		return false
	}
	k.pushing[n] = struct{}{}
	if k.last[n] == nil {
		k.last[n] = map[trigger]time.Duration{}
	}
	now := k.cfg.Clock.Monotonic()
	k.last[n][anyPush], k.last[n][why] = now, now
	if why != resync {
		k.work.Add(1)
	}
	return true
}

// push sends the time to a node begin took.
func (k *Keeper[K]) push(ctx context.Context, n K) {
	res, err := k.cfg.Sync(ctx, n)
	k.mu.Lock()
	delete(k.pushing, n)
	k.mu.Unlock()
	log := k.cfg.Logger.With(slog.Any("node", n))
	switch {
	case ctx.Err() != nil:
	case err != nil:
		log.Warn("matter.controller.time.sync_failed", slog.Any("err", err))
	case res.Declined:
		log.Info("matter.controller.time.declined")
	default:
		log.Info("matter.controller.time.synced")
	}
	if res.Zone != nil && ctx.Err() == nil {
		log.Warn("matter.controller.time.zone_failed", slog.Any("err", res.Zone))
	}
}
