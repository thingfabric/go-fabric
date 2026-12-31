// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"sync"

	"thingfabric.dev/go-fabric/client/interaction"
)

// maxPendingJobs is the bound past which the report consumer waits for
// the node's jobs to drain — matter.js MAX_PENDING_JOBS
// (packages/node/src/node/client/ClientStructure.ts:57 at 2fc8945be,
// applied at :483-485).
const maxPendingJobs = 100

// maxPendingJobBytes is the bound of what the pending jobs hold — the events
// and encoded values of their reports ([jobCharge]) — past which the report
// consumer waits as well. A report counts against its session's bound only
// until it is consumed (client/interaction.DefaultMaxReportBytesPerSession);
// this keeps what waits behind the consumer within the same number of bytes,
// and one report more for each that waits. The module's own: matter.js counts
// the jobs alone.
const maxPendingJobBytes = interaction.DefaultMaxReportBytesPerSession

// jobQueue is a node's serial FIFO of the store writes and hook deliveries
// of subscription reports, so a report's final StatusResponse is not gated
// on the store or on host hooks: matter.js ClientStructure.mutate's queue
// (ClientStructure.ts:431-454).
// One goroutine runs the jobs in insertion order while any are queued;
// none runs while the queue is empty.
type jobQueue struct {
	mu      sync.Mutex
	jobs    []queuedJob
	running bool
	// held is what the jobs pending hold, the running one included.
	held int
	// drained is closed when the run that is under way ends with the
	// queue empty; nil while none runs.
	drained chan struct{}
}

// queuedJob is a job and the bytes it holds until it ran.
type queuedJob struct {
	run  func()
	held int
}

func newJobQueue() *jobQueue { return &jobQueue{} }

// enqueue appends job; past maxPendingJobs it waits until the queue has
// drained — the back-pressure of ClientStructure.ts:483-485 (`if
// (pendingJobs > MAX_PENDING_JOBS) await queue`). That wait takes no
// context, because the callers that reach it have none to give: a job is
// queued from a subscription's callbacks (Updated, KeepaliveReceived,
// ActiveChanged), and the context of the request that established the
// subscription ended with that request.
//
//nolint:contextcheck // the back-pressure runs in subscription callbacks, which outlive the request context their closures were built under
func (q *jobQueue) enqueue(job func()) {
	q.throttle(q.add(job))
}

// throttle is enqueue's back-pressure for a job [jobQueue.add] queued
// in a full queue, one with more than maxPendingJobs jobs or
// maxPendingJobBytes held by them: it waits until the queue has drained.
//
//nolint:contextcheck // as enqueue: the callers are subscription callbacks without a live context
func (q *jobQueue) throttle(full bool) {
	if full {
		q.wait()
	}
}

// add appends job as the queue's last, starts the run when none is under
// way and reports whether the queue is full ([jobQueue.throttle]).
// It never waits: [Node.Stop] hands the queue the store's final flush
// with it once its context has ended.
func (q *jobQueue) add(job func()) (full bool) { return q.addHolding(job, 0) }

// addHolding is add for a job that holds held bytes until it ran.
func (q *jobQueue) addHolding(job func(), held int) (full bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs = append(q.jobs, queuedJob{run: job, held: held})
	q.held += held
	pending := len(q.jobs)
	if q.running {
		pending++
	} else {
		q.running = true
		q.drained = make(chan struct{})
		go q.run()
	}
	return pending > maxPendingJobs || q.held > maxPendingJobBytes
}

// claim is add for a job its caller runs itself when it can: with the
// queue idle it marks the queue running and returns true, and the caller
// runs job with [jobQueue.runClaimed] — so a job added meanwhile waits
// for it; with a job pending it adds job as the last and returns false.
// held is what the job holds, for a job added. It never waits, so a job may
// reach it.
func (q *jobQueue) claim(job func(), held int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.running {
		q.jobs = append(q.jobs, queuedJob{run: job, held: held})
		q.held += held
		return false
	}
	q.running = true
	q.drained = make(chan struct{})
	return true
}

// runClaimed runs the job [jobQueue.claim] claimed the queue for on the
// caller's goroutine, then hands the jobs added meanwhile to the queue's
// own run, or ends the run when none was.
func (q *jobQueue) runClaimed(job func()) {
	defer func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if len(q.jobs) > 0 {
			go q.run()
			return
		}
		q.running = false
		close(q.drained)
		q.drained = nil
	}()
	job()
}

// run runs the queued jobs in order until none is left.
func (q *jobQueue) run() {
	for {
		q.mu.Lock()
		if len(q.jobs) == 0 {
			q.running = false
			close(q.drained)
			q.drained = nil
			q.mu.Unlock()
			return
		}
		job := q.jobs[0]
		q.jobs[0] = queuedJob{}
		q.jobs = q.jobs[1:]
		q.mu.Unlock()
		job.run()
		q.mu.Lock()
		q.held -= job.held
		q.mu.Unlock()
	}
}

// wait returns once every queued job has run — the drain of
// ClientStructure.ts:496-501. A job must not call it.
func (q *jobQueue) wait() { _ = q.waitContext(context.Background()) }

// waitContext is wait within ctx: when ctx ends first it returns ctx's
// error and the queue goes on running its jobs. matter.js's drain has no
// deadline to break; a Go caller hands one in (Node.Stop), and a job runs
// host hooks that may block.
func (q *jobQueue) waitContext(ctx context.Context) error {
	for {
		q.mu.Lock()
		drained := q.drained
		q.mu.Unlock()
		if drained == nil {
			return nil
		}
		select {
		case <-drained:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
