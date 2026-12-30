// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/action/client/ClientInteraction.ts (matter.js) — pin lifts are followed function by function.

package interaction

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/schema"
)

// maxCommandRef is the highest command reference the batcher hands out
// before it wraps to 1 — matter.js MAX_COMMAND_REF
// (packages/protocol/src/action/client/ClientInteraction.ts:117 at 2fc8945be).
const maxCommandRef = 0xffff

// maxPathsPerInvoke is the peer's limit, at least 1 —
// `this.#exchangeProvider.maxPathsPerInvoke ?? 1`
// (packages/protocol/src/action/client/ClientInteraction.ts:731 at
// 2fc8945be).
func (c *Interaction) maxPathsPerInvoke() int {
	return max(c.provider.Limits().MaxPathsPerInvoke, 1)
}

// batchable reports whether a single command with opts may join an
// automatic batch — matter.js isBatchable (ClientInteraction.ts:204-235):
// a command for endpoint 0 (the root endpoint, the commissioning flow's)
// and one that sets anything the batch request does not rebuild —
// BatchDuration disabled, a timed or suppressed invoke, an expected
// processing time, the extended fail-safe timeout, an MRP delay, the
// Large Message quality, an interaction model revision other than the
// default (:215-217), a DelayReportData (:222), an address override
// (:229), an existing session required (ClientInteraction.ts:230 at
// 2fc8945be), OmitFalseFlags (omitFalseFlags, ClientInteraction.ts:223 at
// 2fc8945be) — goes on its own. Network does not block (:211): it picks the
// batch's lane (:775). beforeDispatch, the remaining field isBatchable
// classifies (:232), is "Server only" (Invoke.ts:53-57) and has no Go
// client option. A command timed-required in the snapshot is a
// timed invoke even with zero options: matter.js's isBatchable reads the
// timedRequest Invoke() inferred from the model (ClientInteraction.ts:219,
// Invoke.ts:140-143). A TimedOff command is batched, unless it has a
// TimedTimeout, which makes it timed (`timedRequest`, Invoke.ts:118): the model
// adds nothing to it with `timed: false` (`cmdData.timed`, Invoke.ts:140-143), and
// the batch goes out untimed ([Interaction.executeBatch]).
func batchable(peer *schema.VersionProfile, path im.ConcreteCommandPath, opts InvokeOptions, own datatype.InteractionModelRevision) bool {
	return path.Endpoint != 0 && !opts.NoBatch && !opts.SuppressResponse &&
		!opts.timedFor(peer, im.CommandInvocation{Path: path}) && opts.ExpectedProcessingTime == 0 &&
		!opts.ExtendedFailSafeTimeout && opts.AdditionalMrpDelay == nil && !opts.large() &&
		(opts.InteractionModelRevision == 0 || opts.InteractionModelRevision == own) &&
		opts.DelayReportData == nil && !opts.AddressOverride.IsValid() && !opts.RequireExistingSession &&
		opts.ResponseArrived == nil && !opts.OmitFalseFlags
}

// batchLane is the commands queued for one network — matter.js BatchLane
// (ClientInteraction.ts:160-169): it has its own timer and sends one batch
// after the other. What waits in one lane delays none of another, which
// counts most in the short window a sleeping peer listens.
type batchLane struct {
	network string
	// pending is the queue in call order (matter.js's Map keeps insertion
	// order, which #partitionBatch relies on).
	pending []*pendingCommand
	// send serializes the lane's batches — the lane's Mutex.
	send sync.Mutex
	// gen numbers the armed timer; a fire of an older generation is
	// stale. armed, deadline and timer are the lane's Timer.
	gen      uint64
	armed    bool
	deadline time.Time
	timer    clock.Timer
}

// pendingCommand is one queued command — matter.js PendingCommand
// (ClientInteraction.ts:148-158).
type pendingCommand struct {
	ref      uint16
	cmd      CommandRequest
	ctx      context.Context
	aborted  bool
	done     chan struct{}
	res      Result
	answered bool
	err      error
	finished bool
	// abandon, set while the command's batch is in flight, counts the
	// command out of it; the caller's abort runs it at once, so the batch
	// stops before the caller returns.
	abandon func()
}

// finish resolves the command once; the caller holds c.batchMu.
func (p *pendingCommand) finish(res Result, answered bool, err error) {
	if p.finished {
		return
	}
	p.finished = true
	p.res, p.answered, p.err = res, answered, err
	close(p.done)
}

// invokeBatched queues one command for the batch of its lane and waits for
// its answer — matter.js ClientInteraction.#invokeWithBatching
// (ClientInteraction.ts:754-833 at 2fc8945be):
//
//   - a closed interaction refuses, and an already-aborted ctx fails
//     before anything is queued (ClientInteraction.ts:755-761);
//   - the peer is connected before the command is queued, so a peer that
//     does not answer costs no other command any time
//     (ClientInteraction.ts:763-773); a close during the connect rejects with
//     the close reason;
//   - the command takes a CommandRef unique in its lane
//     (ClientInteraction.ts:844-857) and waits for the lane's timer:
//     BatchDuration, 0 Instant (ClientInteraction.ts:806); a timer with more
//     than that left starts again with it (ClientInteraction.ts:808-815);
//   - an abort of ctx rejects this command; the rest of its batch goes out
//     (ClientInteraction.ts:792-804).
func (c *Interaction) invokeBatched(ctx context.Context, cmd CommandRequest, opts InvokeOptions) (Result, bool, error) {
	c.closeMu.Lock()
	closed := c.closed
	c.closeMu.Unlock()
	if closed != nil {
		return Result{}, false, closed
	}
	if err := ctx.Err(); err != nil {
		return Result{}, false, err
	}
	opts.Network = c.networkFor(opts.Network)
	if err := c.provider.Connect(ctx, opts.exchangeOptions()); err != nil {
		return Result{}, false, c.closeReasonOr(err)
	}
	c.batchMu.Lock()
	c.closeMu.Lock()
	closed = c.closed
	c.closeMu.Unlock()
	if closed != nil {
		c.batchMu.Unlock()
		return Result{}, false, closed
	}
	lane := c.laneFor(opts.Network)
	ref, err := c.allocateCommandRef(lane)
	if err != nil {
		c.batchMu.Unlock()
		return Result{}, false, err
	}
	p := &pendingCommand{ref: ref, cmd: cmd, ctx: ctx, done: make(chan struct{})}
	lane.pending = append(lane.pending, p)
	c.armLane(lane, max(opts.BatchDuration, 0)) //nolint:contextcheck // a batch outlives any one caller's context (ClientInteraction.ts:944-968)
	c.batchMu.Unlock()

	select {
	case <-p.done:
		return p.res, p.answered, p.err
	case <-ctx.Done():
		c.batchMu.Lock()
		defer c.batchMu.Unlock()
		if p.finished {
			// The answer and the abort raced; the answer stands.
			return p.res, p.answered, p.err
		}
		p.aborted = true
		lane.remove(p)
		p.finish(Result{}, false, ctx.Err())
		if p.abandon != nil {
			p.abandon()
		}
		return Result{}, false, ctx.Err()
	}
}

// closeReasonOr is the close reason once the interaction closed, else err.
func (c *Interaction) closeReasonOr(err error) error {
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	if c.closed != nil {
		return c.closed
	}
	return err
}

// laneFor is #batchLaneFor (ClientInteraction.ts:835-842); the caller
// holds c.batchMu.
func (c *Interaction) laneFor(network string) *batchLane {
	if c.lanes == nil {
		c.lanes = make(map[string]*batchLane)
	}
	lane := c.lanes[network]
	if lane == nil {
		lane = &batchLane{network: network}
		c.lanes[network] = lane
	}
	return lane
}

// allocateCommandRef is #allocateCommandRef (ClientInteraction.ts:844-857):
// the next CommandRef from 1 up to 0xFFFF, wrapping, that no command
// queued in the lane holds. The caller holds c.batchMu.
func (c *Interaction) allocateCommandRef(lane *batchLane) (uint16, error) {
	if c.nextCommandRef == 0 {
		c.nextCommandRef = 1
	}
	start := c.nextCommandRef
	for {
		ref := c.nextCommandRef
		if c.nextCommandRef >= maxCommandRef {
			c.nextCommandRef = 1
		} else {
			c.nextCommandRef++
		}
		if !lane.holds(ref) {
			return ref, nil
		}
		if c.nextCommandRef == start {
			return 0, errors.New("interaction: no available commandRef values")
		}
	}
}

func (l *batchLane) holds(ref uint16) bool {
	for _, p := range l.pending {
		if p.ref == ref {
			return true
		}
	}
	return false
}

func (l *batchLane) remove(p *pendingCommand) {
	for i, q := range l.pending {
		if q == p {
			l.pending = append(l.pending[:i], l.pending[i+1:]...)
			return
		}
	}
}

// armLane starts the lane's timer for d, or restarts a running one with d
// when d ends sooner (ClientInteraction.ts:806-823). Instant (d of 0) is
// not a clock timer: the flush runs on a goroutine of its own after a
// yield, so every command another goroutine queues meanwhile shares the
// batch — Go's stand-in for matter.js's next macrotask. The caller holds
// c.batchMu.
func (c *Interaction) armLane(lane *batchLane, d time.Duration) {
	now := c.clock.Now()
	if lane.armed {
		if !now.Add(d).Before(lane.deadline) {
			return
		}
		if lane.timer != nil {
			lane.timer.Stop()
		}
	}
	lane.gen++
	gen := lane.gen
	lane.armed, lane.deadline, lane.timer = true, now.Add(d), nil
	fire := func() { c.flushLane(lane, gen) }
	if d == 0 {
		go func() {
			runtime.Gosched()
			fire()
		}()
		return
	}
	// The flush runs apart from the timer's callback: a test clock fires
	// inside its Advance, which must not wait for the batch's exchange.
	lane.timer = c.clock.AfterFunc(d, func() { go fire() })
}

// flushLane is #flushBatch (ClientInteraction.ts:859-884): the lane's
// queue is taken as one batch and cleared for the next, partitioned into
// sub-batches of unique command paths, and the sub-batches go one after
// the other under the lane's send lock. A sub-batch reached after the
// interaction closed is rejected with the close reason (:876-882).
func (c *Interaction) flushLane(lane *batchLane, gen uint64) {
	c.batchMu.Lock()
	if lane.gen != gen || !lane.armed {
		c.batchMu.Unlock()
		return
	}
	lane.armed, lane.timer = false, nil
	cmds := lane.pending
	lane.pending = nil
	c.batchMu.Unlock()
	if len(cmds) == 0 {
		return
	}
	c.closeMu.Lock()
	if closed := c.closed; closed != nil {
		c.closeMu.Unlock()
		c.rejectAll(cmds, closed)
		return
	}
	c.inflight.Add(1)
	c.closeMu.Unlock()
	c.flushing.Add(1)
	defer c.flushing.Add(-1)
	defer c.inflight.Done()
	for _, batch := range partitionBatch(cmds) {
		lane.send.Lock()
		c.closeMu.Lock()
		closed := c.closed
		c.closeMu.Unlock()
		if closed != nil {
			c.rejectAll(batch, closed)
		} else {
			c.executeBatch(batch, lane.network)
		}
		lane.send.Unlock()
	}
}

// rejectAll rejects every command of cmds not yet resolved with err.
func (c *Interaction) rejectAll(cmds []*pendingCommand, err error) {
	c.batchMu.Lock()
	defer c.batchMu.Unlock()
	for _, p := range cmds {
		p.finish(Result{}, false, err)
	}
}

// partitionBatch is #partitionBatch (ClientInteraction.ts:890-916): a
// greedy fill where each command goes into the first sub-batch that does
// not yet hold its path, so no InvokeRequest names one path twice.
func partitionBatch(cmds []*pendingCommand) [][]*pendingCommand {
	if len(cmds) <= 1 {
		return [][]*pendingCommand{cmds}
	}
	type sub struct {
		paths map[im.ConcreteCommandPath]bool
		cmds  []*pendingCommand
	}
	var subs []*sub
	for _, p := range cmds {
		key := p.cmd.Path()
		placed := false
		for _, s := range subs {
			if !s.paths[key] {
				s.paths[key] = true
				s.cmds = append(s.cmds, p)
				placed = true
				break
			}
		}
		if !placed {
			subs = append(subs, &sub{paths: map[im.ConcreteCommandPath]bool{key: true}, cmds: []*pendingCommand{p}})
		}
	}
	out := make([][]*pendingCommand, len(subs))
	for i, s := range subs {
		out[i] = s.cmds
	}
	return out
}

// executeBatch sends one sub-batch and hands each command its answer —
// matter.js #executeBatch (ClientInteraction.ts:918-1016):
//
//   - commands aborted between the snapshot and the send are dropped
//     (ClientInteraction.ts:922-926);
//   - the exchange goes on while a single caller still waits for its
//     answer, and stops with the last one's abort
//     (ClientInteraction.ts:937-966);
//   - a batch above the peer's MaxPathsPerInvoke is split as an invoke of
//     several commands is (ClientInteraction.ts:973-977), each part on an
//     exchange of its own and a part of one command without its CommandRef;
//   - the answers are demultiplexed by CommandRef
//     (ClientInteraction.ts:979-999); a command left without an answer
//     resolves unanswered (ClientInteraction.ts:1001-1006), and an exchange
//     error rejects the commands of its part (ClientInteraction.ts:1007-1012).
func (c *Interaction) executeBatch(batch []*pendingCommand, network string) {
	c.batchMu.Lock()
	live := batch[:0:0]
	for _, p := range batch {
		if !p.aborted && !p.finished {
			live = append(live, p)
		}
	}
	c.batchMu.Unlock()
	if len(live) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	unabandoned := int32(len(live)) //nolint:gosec // a lane holds at most 0xFFFF commands
	stops := make([]func() bool, 0, len(live))
	c.batchMu.Lock()
	for _, p := range live {
		var once sync.Once
		abandon := func() {
			once.Do(func() {
				if atomic.AddInt32(&unabandoned, -1) == 0 {
					cancel()
				}
			})
		}
		p.abandon = abandon
		stops = append(stops, context.AfterFunc(p.ctx, abandon))
	}
	c.batchMu.Unlock()
	defer func() {
		c.batchMu.Lock()
		for _, p := range live {
			p.abandon = nil
		}
		c.batchMu.Unlock()
		for _, stop := range stops {
			stop()
		}
	}()
	// Untimed whatever the commands are, as matter.js's batch request, which has
	// `timed: false` (ClientInteraction.ts:968-972): a timed command is never
	// queued (batchable), one that is TimedOff is.
	opts := InvokeOptions{ClientRequest: ClientRequest{Network: network}, TimedOff: true}
	maxPaths := c.maxPathsPerInvoke()
	var wg sync.WaitGroup
	for start := 0; start < len(live); start += maxPaths {
		part := live[start:min(start+maxPaths, len(live))]
		wg.Go(func() {
			cmds := make([]CommandRequest, len(part))
			refs := make([]uint16, len(part))
			for i, p := range part {
				cmds[i], refs[i] = p.cmd, p.ref
			}
			out := make([]Result, len(part))
			answered := make([]bool, len(part))
			err := c.invokeBatch(ctx, tracing.Span{}, cmds, refs, out, answered, opts)
			if err != nil {
				err = c.closeReasonOr(err)
			}
			c.batchMu.Lock()
			defer c.batchMu.Unlock()
			for i, p := range part {
				if p.aborted {
					continue
				}
				if err != nil {
					p.finish(Result{}, false, err)
					continue
				}
				p.finish(out[i], answered[i], nil)
			}
		})
	}
	wg.Wait()
}

// closeBatches rejects every queued command with reason and stops the
// lanes' timers — the batching half of ClientInteraction.close
// (ClientInteraction.ts:301-309).
func (c *Interaction) closeBatches(reason error) {
	c.batchMu.Lock()
	defer c.batchMu.Unlock()
	for _, lane := range c.lanes {
		if lane.timer != nil {
			lane.timer.Stop()
		}
		lane.armed, lane.timer = false, nil
		lane.gen++
		for _, p := range lane.pending {
			p.finish(Result{}, false, reason)
		}
		lane.pending = nil
	}
}
