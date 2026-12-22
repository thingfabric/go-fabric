// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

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

// restartMarkTimeout is the time within which the endpoint's first change of
// CurrentSessions is put down to the restart its StartUp event told of.
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:13-18
// at 0bd06f2.
const restartMarkTimeout = 30 * time.Second

// leftoverSweepRetryDelay is the wait after an EndSession failed in a sweep;
// the next batch end after it starts the sweep once more.
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:20-21
// at 0bd06f2.
const leftoverSweepRetryDelay = 30 * time.Second

// maxFailedLeftoverSweeps is the number of failed sweeps after which an
// endpoint gets no more of them, so that a camera which refuses EndSession is
// not asked forever.
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:23-27
// at 0bd06f2.
const maxFailedLeftoverSweeps = 3

// sessionPeer is one CurrentSessions entry as the watch reads it.
type sessionPeer struct {
	id         uint16
	peerNodeID datatype.NodeID
}

// watchIO is what the watch reads and does. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:29-43
// at 0bd06f2.
type watchIO interface {
	// localNodeID is the controller's own node id, the PeerNodeID of its
	// sessions.
	localNodeID() datatype.NodeID
	providerEndpoints(nodeID datatype.NodeID) []datatype.EndpointNumber
	// currentSessions is the provider's CurrentSessions from the image;
	// ok false without the cluster.
	currentSessions(t target) (sessions []sessionPeer, ok bool)
	// requestorSessionIDs are the ids in the local requestor's entries for the
	// provider, whichever route made them.
	requestorSessionIDs(t target) map[uint16]bool
	// endSession is EndSession for a session unknown to all local records.
	endSession(ctx context.Context, k sessionKey) error
	// reported is an endpoint's report, reduced to this controller: present is
	// its ids in CurrentSessions.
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
	// failures counts the sweeps with a failed EndSession; the next one
	// waits until retryAt.
	failures int
	retryAt  time.Time
}

// sessionWatch watches each camera's CurrentSessions (§11.5.5.1). It waits for
// the end of a report batch before it reports a change: a restart is told by a
// StartUp event, which can stand before or after the change in the batch. When
// an endpoint's first batch of a run ends, it sweeps. A session of this
// controller that the camera lists and the local requestor has no entry for is
// a leftover of a run that did not send EndSession, and holds its streams
// until it is ended. The sweep waits while an offer to the endpoint is in
// flight; one whose EndSession failed runs again after
// leftoverSweepRetryDelay, at most maxFailedLeftoverSweeps times.
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:45-252
// at 0bd06f2.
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
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:91-98
// at 0bd06f2.
func (w *sessionWatch) currentSessionsChanged(t target) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.endpoint(t).changed = true
}

// startedUp records the node's StartUp event. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:100-103
// at 0bd06f2.
func (w *sessionWatch) startedUp(nodeID datatype.NodeID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := w.node(nodeID)
	n.restartUntil = w.clk.Now().Add(restartMarkTimeout)
	for _, e := range n.endpoints {
		e.restartUsed = false
	}
}

// establishingDo runs work with the endpoint marked as establishing. It is for
// requests after which the camera can have a session the local requestor does
// not know yet.
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:105-116
// at 0bd06f2.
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

// reportCompleted is a report batch of the node applied: its state is
// current. The endpoints that changed are reported first, then, while the
// node is not swept, the other provider endpoints. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:123-155
// at 0bd06f2.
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
// Mirrors matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:157-167
// at 0bd06f2.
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

// endpointAdded makes a later batch end look for provider endpoints
// again. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:169-172
// at 0bd06f2.
func (w *sessionWatch) endpointAdded(nodeID datatype.NodeID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.node(nodeID).swept = false
}

// sweepAgain makes the next batch end sweep the endpoint again, for a
// session this controller gave up and could not end. Mirrors
// matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:174-180
// at 0bd06f2.
func (w *sessionWatch) sweepAgain(t target) {
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.endpoint(t)
	e.swept, e.failures, e.retryAt = false, 0, time.Time{}
	w.node(t.nodeID).swept = false
}

// nodeRemoved forgets the node, but for the offers in flight to it.
// Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:182-194
// at 0bd06f2.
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

// sweep ends, once per endpoint and run, the sessions the camera holds for
// this controller that no local record names, one after the other in id
// order on a goroutine of the watch. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:196-222
// at 0bd06f2.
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
		failed := false
		for _, id := range leftovers {
			if err := w.endLeftover(sessionKey{t, id}); err != nil {
				w.log.Warn("camera.sweep.end_failed", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("webrtc_session_id", int(id)), slog.Any("err", err))
				failed = true
			}
		}
		if failed {
			w.sweepFailed(t)
		}
	}()
}

// sweepFailed schedules the next sweep of the endpoint, or leaves it after
// maxFailedLeftoverSweeps. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:224-240
// at 0bd06f2.
func (w *sessionWatch) sweepFailed(t target) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := w.nodes[t.nodeID]
	if n == nil {
		return
	}
	e := n.endpoints[t.endpointID]
	if e == nil || !e.swept {
		// The endpoint was reset during the EndSession, by a node's removal or
		// by sweepAgain.
		return
	}
	e.failures++
	if e.failures >= maxFailedLeftoverSweeps {
		w.log.Warn("camera.sweep.given_up", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("endpoint", int(t.endpointID)), slog.Int("count", e.failures))
		e.failures, e.retryAt = 0, time.Time{}
		return
	}
	e.retryAt = w.clk.Now().Add(leftoverSweepRetryDelay)
	e.swept, n.swept = false, false
}

// endLeftover ends one leftover; NOT_FOUND is a session already gone. The
// EndSession runs within the device cleanup budget, so one the camera
// never answers ends at the deadline (review II, R2-P6-conc-2210). Mirrors
// matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessionWatch.ts:242-251
// at 0bd06f2.
func (w *sessionWatch) endLeftover(k sessionKey) error {
	ctx, cancel := clock.WithTimeout(w.ctx, w.clk, deviceCleanupBudget)
	defer cancel()
	if err := w.io.endSession(ctx, k); err != nil {
		if deviceForgotSession(err) {
			return nil
		}
		return err
	}
	w.log.InfoContext(ctx, "camera.sweep.ended", slog.Uint64("node_id", uint64(k.nodeID)), slog.Int("endpoint", int(k.endpointID)), slog.Int("webrtc_session_id", int(k.id)))
	return nil
}

// wait waits for the sweeps in flight.
func (w *sessionWatch) wait() { w.work.Wait() }

// stop waits for the sweeps in flight; a sweep asked for afterwards — a
// report hook already running when the Service closed — starts nothing,
// so no Add follows the Wait (review II, R2-P1-cam-b-05).
func (w *sessionWatch) stop() {
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()
	w.work.Wait()
}
