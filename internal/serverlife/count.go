// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package serverlife

import (
	"context"
	"sync"
)

// Count counts work that runs or is queued, for a wait that a context bounds:
// a WaitGroup whose Wait takes a context and needs no goroutine of its own, so
// that a wait for nothing succeeds also under a context that has ended. The zero
// value counts nothing yet. A Count must not be copied after first use. It is
// safe for concurrent use.
type Count struct {
	mu sync.Mutex
	n  int
	// idle closes when n returns to zero, nil while n is zero.
	idle chan struct{}
}

// Add counts one piece of work; [Count.Done] ends it.
func (c *Count) Add() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n == 0 {
		c.idle = make(chan struct{})
	}
	c.n++
}

// Done ends a piece of work [Count.Add] counted.
func (c *Count) Done() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n--
	if c.n == 0 {
		close(c.idle)
		c.idle = nil
	}
}

// Wait waits until no work is counted, work added meanwhile included, or until ctx
// is done; it returns ctx's error then, and nil when there was nothing to wait for.
func (c *Count) Wait(ctx context.Context) error {
	c.mu.Lock()
	idle := c.idle
	c.mu.Unlock()
	if idle == nil {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
	}
	select {
	case <-idle:
		return nil
	default:
		return ctx.Err()
	}
}
