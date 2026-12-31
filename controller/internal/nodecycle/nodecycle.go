// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/controller/NodeProcessor.ts (matterjs-server) — pin lifts are followed function by function.

// Package nodecycle runs a piece of work on every registered node over and
// over: node after node with a pause between two, so that a cycle does not
// reach a mesh as a burst, and long-idle-time nodes beside it, because one
// of them can hold an interaction for hours. The time service and the
// refresh rules of a controller each run on a [Cycle].
package nodecycle

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// Spacing is the pause between two nodes of one cycle (matterjs-server
// packages/ws-controller/src/controller/NodeProcessor.ts:17 at 9df552b,
// INTER_NODE_DELAY).
const Spacing = 2 * time.Second

// NodeLimit is how long a cycle waits for the work on one node before it ends
// that work and goes on to the next; the node's turn comes again with the next
// cycle. Without it a node that keeps an interaction going, by ever more report
// chunks for example, would hold the others for as long as it likes: each wait for
// a message is bounded, their number is not. The source has no such limit
// (#processAll awaits processNode, matterjs-server
// packages/ws-controller/src/controller/NodeProcessor.ts:216 at 9df552b). A read of
// matter.js has none either (packages/protocol/src/action/client/ClientInteraction.ts:350
// at 2fc8945be, over readDataReports). The value is this module's judgement: above the
// 255 s matter.js gives the CASE connection of a commissioning
// (DEFAULT_CASE_CONNECTION_TIMEOUT,
// packages/protocol/src/peer/ControllerCommissioner.ts:130 at 2fc8945be) and the 90 s it
// gives a connection by default (defaultConnectionTimeout,
// packages/protocol/src/peer/PeerTimingParameters.ts:190), so that work which begins with a new session is not cut.
const NodeLimit = 5 * time.Minute

// Config configures a [Cycle] over nodes named by their ids. Clock, Logger,
// First, Interval, Eligible, Deferred and Process are required.
type Config struct {
	Clock  clock.Clock
	Logger *slog.Logger
	// First is the time from the first registration to the first cycle. It is
	// asked again when a node registers after the last one left.
	First func() time.Duration
	// Interval is the time from the end of a cycle to the next.
	Interval time.Duration
	// NextDelay, when set, is asked as a cycle starts and replaces Interval
	// for the one after it. One that is not positive leaves Interval.
	NextDelay func() time.Duration
	// Eligible is whether a node takes part now. It is asked before a node
	// is waited for and again before it is processed.
	Eligible func(id string) bool
	// Deferred is whether the node is a long-idle-time one.
	Deferred func(id string) bool
	// Process does the work on one node. It handles its own errors and
	// returns when ctx ends, which is when the cycle is closed and, for a
	// node that is not a deferred one, after [NodeLimit].
	Process func(ctx context.Context, id string)
	// OnStart, when set, is called as a cycle starts, before it takes the
	// list of nodes: one that registers later sees its effect.
	OnStart func()
}

// Cycle is the running work. Its methods are safe for concurrent use; no
// callback is called with its lock held.
type Cycle struct {
	cfg  Config
	life context.Context
	end  context.CancelFunc
	work sync.WaitGroup

	mu    sync.Mutex
	nodes []string // in the order they registered
	// timer is the armed cycle's, nil while none is; armed names it, so
	// that a timer that fired as it was stopped starts nothing.
	timer clock.Timer
	armed uint64
	// next is the delay of the next cycle, 0 for First's.
	next     time.Duration
	arming   bool
	running  bool
	deferred map[string]struct{} // the deferred nodes being processed
	closed   bool
}

// New returns a Cycle without nodes. It starts with the first one.
func New(cfg Config) *Cycle {
	c := &Cycle{cfg: cfg, deferred: map[string]struct{}{}}
	c.life, c.end = context.WithCancel(context.Background()) //nolint:gosec // G118: Close calls c.end
	return c
}

// Register adds id and reports whether it is new. The first node arms the
// first cycle.
func (c *Cycle) Register(id string) bool {
	c.mu.Lock()
	added := !c.closed && !slices.Contains(c.nodes, id)
	if added {
		c.nodes = append(c.nodes, id)
	}
	c.mu.Unlock()
	c.arm()
	return added
}

// Unregister removes id and reports whether it was there. The last one stops
// the cycle: the next node to register starts over with First.
func (c *Cycle) Unregister(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := slices.Index(c.nodes, id)
	if i < 0 {
		return false
	}
	c.nodes = slices.Delete(c.nodes, i, i+1)
	if len(c.nodes) == 0 {
		c.disarmLocked()
		c.next = 0
	}
	return true
}

// Has reports whether id is registered.
func (c *Cycle) Has(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Contains(c.nodes, id)
}

// Go runs f beside the cycle, as work [Cycle.Close] ends and waits for. A
// closed Cycle does not run it.
func (c *Cycle) Go(f func(ctx context.Context)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.work.Go(func() { f(c.life) })
	}
}

// Close ends the cycle and waits until no Process and no Go runs, or until
// ctx ends, whose error it returns then; a later Close waits again. The
// context of the work ends first, a deferred node's too: the reference
// leaves those running (#processingPromise, matterjs-server
// packages/ws-controller/src/controller/NodeProcessor.ts:142-151 at 9df552b)
// because its waits cannot be ended. It must not be called from a callback.
func (c *Cycle) Close(ctx context.Context) error {
	c.mu.Lock()
	c.closed = true
	c.disarmLocked()
	c.mu.Unlock()
	c.end()
	done := make(chan struct{})
	go func() { c.work.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Cycle) disarmLocked() {
	c.armed++
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}

// arm arms the next cycle when there are nodes and none is armed or runs.
func (c *Cycle) arm() {
	c.mu.Lock()
	if !c.idleLocked() || c.arming {
		c.mu.Unlock()
		return
	}
	c.arming = true
	defer func() { c.arming = false; c.mu.Unlock() }()
	for c.idleLocked() {
		next := c.next
		d := next
		if d <= 0 {
			c.mu.Unlock()
			if d = c.cfg.First(); d <= 0 {
				d = c.cfg.Interval
			}
			c.mu.Lock()
		}
		if c.next != next || !c.idleLocked() {
			continue // the nodes changed meanwhile
		}
		c.armed++
		armed := c.armed
		c.timer = c.cfg.Clock.AfterFunc(d, func() { c.start(armed) })
	}
}

func (c *Cycle) idleLocked() bool {
	return !c.closed && len(c.nodes) > 0 && c.timer == nil && !c.running
}

// start runs the cycle its timer was armed as.
func (c *Cycle) start(armed uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.armed != armed || c.timer == nil {
		return
	}
	c.timer, c.running = nil, true
	c.work.Go(c.run)
}

// run is one cycle. Mirrors matterjs-server
// packages/ws-controller/src/controller/NodeProcessor.ts:177-232 at 9df552b
// (#processAll).
func (c *Cycle) run() {
	next := c.cfg.Interval
	if c.cfg.NextDelay != nil {
		if d := c.cfg.NextDelay(); d > 0 {
			next = d
		}
	}
	if c.cfg.OnStart != nil {
		c.cfg.OnStart()
	}
	c.mu.Lock()
	if len(c.nodes) > 0 {
		c.next = next
	}
	nodes := slices.Clone(c.nodes)
	c.mu.Unlock()

	var held []string
	processed := 0
	for _, id := range nodes {
		if c.life.Err() != nil {
			break
		}
		if !c.takesPart(id) {
			continue
		}
		if c.cfg.Deferred(id) {
			held = append(held, id)
			continue
		}
		// The node may have left or been served otherwise during the pause.
		if processed > 0 && (!clock.Sleep(c.cfg.Clock, Spacing, c.life.Done()) || !c.takesPart(id)) {
			continue
		}
		processed++
		c.process(id)
	}
	c.mu.Lock()
	c.running = false
	c.mu.Unlock()
	// The next cycle does not wait for the deferred nodes.
	c.arm()
	c.startDeferred(held)
	c.cfg.Logger.Debug("matter.controller.node_cycle.done", slog.Int("processed", processed), slog.Int("deferred", len(held)))
}

func (c *Cycle) takesPart(id string) bool { return c.Has(id) && c.cfg.Eligible(id) }

// process is a node's turn in the cycle, at most [NodeLimit] long.
func (c *Cycle) process(id string) {
	ctx, cancel := clock.WithTimeout(c.life, c.cfg.Clock, NodeLimit)
	defer cancel()
	c.cfg.Process(ctx, id)
	if ctx.Err() != nil && c.life.Err() == nil {
		c.cfg.Logger.Warn("matter.controller.node_cycle.node_overdue", slog.String("node", id), slog.Duration("timeout", NodeLimit))
	}
}

// startDeferred processes the held nodes at once and beside each other, without
// [NodeLimit]: such a node answers when it wakes. One that an earlier cycle still
// processes is left out, as a second interaction would wait behind the first.
// Mirrors matterjs-server
// packages/ws-controller/src/controller/NodeProcessor.ts:240-268 at 9df552b
// (#startLongIdleTimeBatch), which leaves out every held node while one of the
// earlier batch is unfinished: there a node that never ends keeps the others from
// being processed again.
func (c *Cycle) startDeferred(held []string) {
	held = slices.DeleteFunc(held, func(id string) bool { return !c.takesPart(id) })
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	for _, id := range held {
		if _, busy := c.deferred[id]; busy {
			continue
		}
		c.deferred[id] = struct{}{}
		c.work.Go(func() {
			c.cfg.Process(c.life, id)
			c.mu.Lock()
			delete(c.deferred, id)
			c.mu.Unlock()
		})
	}
}
