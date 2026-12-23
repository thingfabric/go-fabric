// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"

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
		return err
	}
	return s.err
}

// notStored is a write that could not be made.
func notStored(err error) *storeWrite {
	s := &storeWrite{done: make(chan struct{}), err: err}
	close(s.done)
	return s
}
