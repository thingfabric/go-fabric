// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/inflight"
)

// storeWrites are a node's writes to its store. A change is made and its
// write added under the node's lock; the writes run one after the other on
// a goroutine of their own, so the store takes them in the order of the
// changes and no lock of the node is held while it does. Whoever needs a
// write's outcome waits for it within a context: the write goes on when the
// waiting ends. The zero value is ready.
type storeWrites struct {
	queue jobQueue
	// io is the context of the writes ([storeWrites.storeIO]).
	io context.Context
	// inflight counts the writes added and not finished, nil outside a
	// fabrictest site.
	inflight *inflight.Group
}

// storeWrite is one write; nil is a change that needs none.
type storeWrite struct {
	done chan struct{}
	err  error
}

// add queues write as the last.
//
//nolint:contextcheck // a write runs under storeIO: a caller's context that ends must not cut it off from state the node holds in memory
func (w *storeWrites) add(write func(io context.Context) error) *storeWrite {
	s := &storeWrite{done: make(chan struct{})}
	w.inflight.Enter(inflight.StoreCalls)
	w.queue.add(func() {
		defer w.inflight.Leave(inflight.StoreCalls)
		defer close(s.done)
		s.err = write(w.storeIO())
	})
	return s
}

// drain waits within ctx for the writes added so far.
func (w *storeWrites) drain(ctx context.Context) error { return w.queue.waitContext(ctx) }

// wait is the write's error, or ctx's when that ended first.
func (s *storeWrite) wait(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if err := until(ctx, s.done); err != nil {
		if errors.Is(context.Cause(ctx), errStoreSlow) {
			return errStoreSlow
		}
		return err
	}
	return s.err
}

// storeWait is how long a node waits for its store where no caller's
// context bounds the wait, and beyond a caller's context for a write that
// takes a change back: long enough for a store another process holds
// locked, and an end where it hangs.
const storeWait = 10 * time.Second

// storeBound is ctx without its end, which comes storeWait after it: for a
// write whose outcome matters also to a caller that gave up.
func (n *Node) storeBound(ctx context.Context) (bound context.Context, cancel context.CancelFunc) {
	bound, end := context.WithCancelCause(context.WithoutCancel(ctx))
	var mu sync.Mutex
	var timer clock.Timer
	done := false
	stop := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			timer = n.clock.AfterFunc(storeWait, func() { end(errStoreSlow) })
		}
	})
	return bound, func() {
		stop()
		mu.Lock()
		defer mu.Unlock()
		done = true
		if timer != nil {
			timer.Stop()
		}
		end(nil)
	}
}

// ownWait is a context of storeWait for a call that has none.
func (n *Node) ownWait() (context.Context, context.CancelFunc) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return n.storeBound(ended)
}

// saved is save for at most storeWait and without ctx's end, which is the
// registry's: for the saves past a commissioning's cut-off. The registry's close
// waits for them, so one the store took while it closes is not reported as lost.
func (n *Node) saved(ctx context.Context, save func(ctx context.Context) error) error {
	ctx, cancel := clock.WithTimeoutCause(context.WithoutCancel(ctx), n.clock, storeWait, errStoreSlow)
	defer cancel()
	return save(ctx)
}

// errStoreSlow: the store did not answer within storeWait.
var errStoreSlow = errors.New("client: the store did not answer")

// then runs next after s, which it was told to wait for by nobody: for the
// log of a write no caller waits for.
func (w *storeWrites) then(s *storeWrite, next func(err error)) {
	if s == nil {
		return
	}
	w.add(func(context.Context) error {
		if s.err != nil {
			next(s.err)
		}
		return nil
	})
}

// notStored is a write that could not be made.
func notStored(err error) *storeWrite {
	s := &storeWrite{done: make(chan struct{}), err: err}
	close(s.done)
	return s
}
