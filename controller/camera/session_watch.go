// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
)

// restartMarkTimeout is how long a StartUp event is remembered, for a
// CurrentSessions that comes back empty in a later report batch.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:13-18
// at 9df552b.
const restartMarkTimeout = 30 * time.Second

// leftoverSweepRetryDelay is the least time between a failed sweep and the
// next.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:20-21
// at 9df552b.
const leftoverSweepRetryDelay = 30 * time.Second

// maxFailedLeftoverSweeps ends the attempts on a camera that will not end its
// sessions.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:23-27
// at 9df552b.
const maxFailedLeftoverSweeps = 3

// sessionPeer is one CurrentSessions entry as the watch reads it.
type sessionPeer struct {
	id         uint16
	peerNodeID datatype.NodeID
}

// watchIO is what the watch reads and does. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:29-43
// at 9df552b.
type watchIO interface {
	// localNodeID is the PeerNodeID to look for.
	localNodeID() datatype.NodeID
	providerEndpoints(nodeID datatype.NodeID) []datatype.EndpointNumber
	// currentSessions is the provider's CurrentSessions from the image;
	// ok false without the cluster.
	currentSessions(t target) (sessions []sessionPeer, ok bool)
	// requestorSessionIDs are the ids a sweep must spare.
	requestorSessionIDs(t target) map[uint16]bool
	// endSession ends a leftover.
	endSession(ctx context.Context, k sessionKey) error
	// reported passes an endpoint's report on; present is our ids in it.
	reported(t target, present map[uint16]bool, restarted bool)
}

// nodeWatch is what the watch knows of a camera node.
type nodeWatch struct {
	// restartUntil: a StartUp event marks every endpoint's first change
	// until then as the restart; zero for no mark.
	restartUntil time.Time
	// swept: every provider endpoint was swept, so a batch end need not
	// look for them.
	swept     bool
	endpoints map[datatype.EndpointNumber]*endpointWatch
}

// endpointWatch is what the watch knows of one endpoint.
type endpointWatch struct {
	// changed: CurrentSessions changed since the last batch end.
	changed bool
	// restartUsed: the endpoint used the node's StartUp mark.
	restartUsed bool
	// establishing counts the offers in flight; the sweep waits for them.
	establishing int
	// swept: the sweep ran, or runs, and is not to run again.
	swept bool
	// missed: this run of the controller left a session on the camera
	// (sweepAgain), and no report need have listed it yet. One sweep does not
	// settle the endpoint then; it is swept with every batch.
	missed bool
	// failures counts the sweeps that left a session listed, in a row; the
	// next one waits until retryAt.
	failures int
	retryAt  time.Time
}

// sessionWatch follows each camera's CurrentSessions (§11.5.5.1) for two
// purposes. It tells the registry of sessions that went away, after a whole
// report batch, since only the batch shows whether a StartUp explains them.
// And it cleans up after an earlier run of the controller: a session of ours
// that no local entry knows still holds streams, so the first batch of an
// endpoint is followed by a sweep that ends it. Failed sweeps are repeated,
// within leftoverSweepRetryDelay and maxFailedLeftoverSweeps; an offer in
// flight holds one off. Once this run has left a session on the camera itself
// (sweepAgain), the sweep follows every batch.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:46-252
// at 9df552b.
type sessionWatch struct {
	io  watchIO
	clk clock.Clock
	log *slog.Logger
	ctx context.Context //nolint:containedctx // the watch's lifetime: a sweep's EndSession outlives the batch end that started it

	mu    sync.Mutex
	nodes map[datatype.NodeID]*nodeWatch
	// stopped refuses new sweeps once the Service closed; work is added
	// under mu, so every Add precedes stop's Wait.
	stopped bool
	work    sync.WaitGroup
}

func newSessionWatch(ctx context.Context, io watchIO, clk clock.Clock, log *slog.Logger) *sessionWatch {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &sessionWatch{io: io, clk: clock.Or(clk), log: log, ctx: ctx, nodes: map[datatype.NodeID]*nodeWatch{}}
}

// node is the record of a node, made when there is none; the caller holds
// mu.
func (w *sessionWatch) node(nodeID datatype.NodeID) *nodeWatch {
	n := w.nodes[nodeID]
	if n == nil {
		n = &nodeWatch{endpoints: map[datatype.EndpointNumber]*endpointWatch{}}
		w.nodes[nodeID] = n
	}
	return n
}

// endpoint is the record of an endpoint, made when there is none; the
// caller holds mu.
func (w *sessionWatch) endpoint(t target) *endpointWatch {
	n := w.node(t.nodeID)
	e := n.endpoints[t.endpointID]
	if e == nil {
		e = &endpointWatch{}
		n.endpoints[t.endpointID] = e
	}
	return e
}

// currentSessionsChanged records a CurrentSessions change of the endpoint
// for the batch end. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:95-102
// at 9df552b.
func (w *sessionWatch) currentSessionsChanged(t target) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.endpoint(t).changed = true
}

// startedUp records the node's StartUp event. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:105-107
// at 9df552b.
func (w *sessionWatch) startedUp(nodeID datatype.NodeID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := w.node(nodeID)
	n.restartUntil = w.clk.Now().Add(restartMarkTimeout)
	for _, e := range n.endpoints {
		e.restartUsed = false
	}
}

// establishingDo holds the sweep off while work runs, for in that time a
// session on the camera without a local entry is a new one and no leftover.
//
// Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:109-120
// at 9df552b.
func establishingDo[T any](w *sessionWatch, t target, work func() (T, error)) (T, error) {
	w.mu.Lock()
	// The record stays while it counts an offer, also past nodeRemoved.
	e := w.endpoint(t)
	e.establishing++
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		e.establishing--
		w.mu.Unlock()
	}()
	return work()
}

// reportCompleted runs when a report batch is in the cache. It tells of the
// endpoints that changed and, until the node is swept, of its other provider
// endpoints too.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:123-155
// at 9df552b.
func (w *sessionWatch) reportCompleted(nodeID datatype.NodeID) {
	w.mu.Lock()
	n := w.node(nodeID)
	sweepPending := !n.swept
	var changed []datatype.EndpointNumber
	for ep, e := range n.endpoints {
		if e.changed {
			e.changed = false
			changed = append(changed, ep)
		}
	}
	w.mu.Unlock()
	slices.Sort(changed)
	var providers []datatype.EndpointNumber
	if sweepPending {
		providers = w.io.providerEndpoints(nodeID)
	}
	for _, ep := range changed {
		w.report(target{nodeID, ep}, true)
	}
	for _, ep := range providers {
		if !slices.Contains(changed, ep) {
			w.report(target{nodeID, ep}, false)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.clk.Now().Before(n.restartUntil) {
		n.restartUntil = time.Time{}
	}
	if sweepPending {
		n.swept = !slices.ContainsFunc(providers, func(ep datatype.EndpointNumber) bool {
			e := n.endpoints[ep]
			return e == nil || !e.swept
		})
	}
}

// report hands one endpoint's report on and sweeps the endpoint; a failing
// handler does not stop the others.
func (w *sessionWatch) report(t target, changed bool) {
	sessions, ok := w.io.currentSessions(t)
	if !ok {
		return
	}
	local := w.io.localNodeID()
	ours := map[uint16]bool{}
	for _, s := range sessions {
		if s.peerNodeID == local {
			ours[s.id] = true
		}
	}
	restarted := changed && w.useRestartMark(t)
	func() {
		defer func() {
			if r := recover(); r != nil {
				w.log.Warn("camera.watch.report_failed", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("endpoint", int(t.endpointID)), slog.Any("panic", r))
			}
		}()
		w.io.reported(t, ours, restarted)
	}()
	w.sweep(t, ours)
}

// useRestartMark consumes the node's StartUp mark for the endpoint.
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:158-167
// at 9df552b.
func (w *sessionWatch) useRestartMark(t target) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.endpoint(t)
	if e.restartUsed || !w.clk.Now().Before(w.node(t.nodeID).restartUntil) {
		return false
	}
	e.restartUsed = true
	return true
}

// endpointAdded has the sweep include an endpoint that was not there before.
//
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:170-172
// at 9df552b.
func (w *sessionWatch) endpointAdded(nodeID datatype.NodeID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.node(nodeID).swept = false
}

// sweepAgain resets the endpoint's sweep, failures included, for a session this
// controller left on the camera: the end of a given-up one failed, or an offer
// went without an answer. The camera may list it in any later report, and the
// image may not have it at the next batch end, so from here on the endpoint is
// swept with every batch.
//
// Mirrors sweepAgain of matterjs-server
// (packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:176-181
// at 9df552b), but for the batches after the next.
// The difference is BD-matterjs-server-Camera-SessionWatch.
func (w *sessionWatch) sweepAgain(t target) {
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.endpoint(t)
	e.swept, e.missed, e.failures, e.retryAt = false, true, 0, time.Time{}
	w.node(t.nodeID).swept = false
}

// nodeRemoved forgets the node, but for the offers in flight to it.
// Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:183-194
// at 9df552b.
func (w *sessionWatch) nodeRemoved(nodeID datatype.NodeID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := w.nodes[nodeID]
	if n == nil {
		return
	}
	n.restartUntil, n.swept = time.Time{}, false
	for ep, e := range n.endpoints {
		if e.establishing == 0 {
			delete(n.endpoints, ep)
			continue
		}
		*e = endpointWatch{establishing: e.establishing}
	}
	if len(n.endpoints) == 0 {
		delete(w.nodes, nodeID)
	}
}

// sweep ends, once per endpoint and run unless one was missed, the sessions the
// camera holds for this controller that no local record names, one after the
// other in id order on a goroutine of the watch. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:196-222
// at 9df552b, which sends them all at once (:203-217).
// The order is BD-matterjs-server-Camera-SessionWatch.
func (w *sessionWatch) sweep(t target, ours map[uint16]bool) {
	w.mu.Lock()
	e := w.endpoint(t)
	if e.swept || e.establishing > 0 || w.clk.Now().Before(e.retryAt) {
		w.mu.Unlock()
		return
	}
	e.swept = true
	w.mu.Unlock()
	held := w.io.requestorSessionIDs(t)
	var leftovers []uint16
	for id := range ours {
		if !held[id] {
			leftovers = append(leftovers, id)
		}
	}
	if len(leftovers) == 0 {
		w.sweepDone(t, sweepIdle)
		return
	}
	slices.Sort(leftovers)
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return
	}
	w.work.Add(1)
	w.mu.Unlock()
	go func() {
		defer w.work.Done()
		result := sweepIdle
		for _, id := range leftovers {
			if w.offerInFlight(t) {
				// The camera may have given one of the ids to the offer's
				// session, which nobody here knows yet.
				result = max(result, sweepHeldOff)
				break
			}
			if w.io.requestorSessionIDs(t)[id] {
				continue // the camera gave it to a new session since the report
			}
			switch ended, err := w.endLeftover(sessionKey{t, id}); {
			case err != nil:
				w.log.Warn("camera.sweep.end_failed", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("webrtc_session_id", int(id)), slog.Any("err", err))
				result = sweepFailed
			case !ended:
				result = max(result, sweepStale)
			default:
				result = max(result, sweepClean)
			}
		}
		w.sweepDone(t, result)
	}()
}

// sweepResult is how a sweep went, the worst of its sessions.
type sweepResult uint8

const (
	// sweepIdle: there was nothing to end.
	sweepIdle sweepResult = iota
	// sweepClean: every session it found was ended.
	sweepClean
	// sweepStale: the camera did not know a session its report lists.
	sweepStale
	// sweepHeldOff: an offer came between; what is left waits for a later sweep.
	sweepHeldOff
	// sweepFailed: an EndSession failed.
	sweepFailed
)

// sweepDone schedules the next sweep of the endpoint: after a failure, until
// maxFailedLeftoverSweeps, and otherwise only where a session was missed. There
// a session the camera lists but does not know counts as a failure, lest such a
// camera gets an EndSession for ever. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:224-240
// at 9df552b for the failures.
func (w *sessionWatch) sweepDone(t target, result sweepResult) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := w.nodes[t.nodeID]
	if n == nil {
		return
	}
	e := n.endpoints[t.endpointID]
	if e == nil || !e.swept {
		// The endpoint is no longer the one the sweep began for (node removal,
		// sweepAgain).
		return
	}
	switch {
	case result == sweepFailed, result == sweepStale && e.missed:
		e.failures++
	case result == sweepHeldOff:
	case !e.missed:
		return
	default:
		e.failures = 0
	}
	if e.failures >= maxFailedLeftoverSweeps {
		w.log.Warn("camera.sweep.given_up", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("endpoint", int(t.endpointID)), slog.Int("count", e.failures))
		e.missed, e.failures, e.retryAt = false, 0, time.Time{}
		return
	}
	if result != sweepIdle && result != sweepHeldOff {
		// Also after success: the image lists an ended session until the
		// camera's next report.
		e.retryAt = w.clk.Now().Add(leftoverSweepRetryDelay)
	}
	e.swept, n.swept = false, false
}

// offerInFlight reports whether an offer to the endpoint is under way.
func (w *sessionWatch) offerInFlight(t target) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := w.nodes[t.nodeID]
	if n == nil {
		return false
	}
	e := n.endpoints[t.endpointID]
	return e != nil && e.establishing > 0
}

// endLeftover ends one leftover; NOT_FOUND is a session already gone, ended
// false. The EndSession runs within the device cleanup budget, so one the camera
// never answers ends at the deadline. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:242-251 at 9df552b.
func (w *sessionWatch) endLeftover(k sessionKey) (ended bool, err error) {
	ctx, cancel := clock.WithTimeout(w.ctx, w.clk, deviceCleanupBudget)
	defer cancel()
	if err := w.io.endSession(ctx, k); err != nil {
		if deviceForgotSession(err) {
			return false, nil
		}
		return false, err
	}
	w.log.InfoContext(ctx, "camera.sweep.ended", slog.Uint64("node_id", uint64(k.nodeID)), slog.Int("endpoint", int(k.endpointID)), slog.Int("webrtc_session_id", int(k.id)))
	return true, nil
}

// wait waits for the sweeps in flight.
func (w *sessionWatch) wait() { w.work.Wait() }

// stop waits for the sweeps in flight; a sweep asked for afterwards — a
// report hook already running when the Service closed — starts nothing,
// so no Add follows the Wait.
func (w *sessionWatch) stop() {
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()
	w.work.Wait()
}
