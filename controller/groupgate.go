// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"sync"
)

// groupGate lets one change of the groups run at a time, and none beside a
// request to them. A change that waits for the requests in flight holds new ones
// off, so requests cannot keep it waiting. Every wait ends with its context,
// which sync.RWMutex has no way to do. The zero value is open.
type groupGate struct {
	mu       sync.Mutex
	changing bool // a change runs, or waits for the requests in flight
	requests int  // in flight
	// moved is closed when one of the two ended; nil while nobody waits.
	moved chan struct{}
}

// request waits until no change runs and holds changes off until release.
func (g *groupGate) request(ctx context.Context) (release func(), err error) {
	if err := g.await(ctx, func() bool { return !g.changing }, func() { g.requests++ }); err != nil {
		return nil, err
	}
	return func() { g.end(func() { g.requests-- }) }, nil
}

// change waits for the change that runs and for the requests in flight, and
// holds both off until release.
func (g *groupGate) change(ctx context.Context) (release func(), err error) {
	if err := g.await(ctx, func() bool { return !g.changing }, func() { g.changing = true }); err != nil {
		return nil, err
	}
	release = func() { g.end(func() { g.changing = false }) }
	if err := g.await(ctx, func() bool { return g.requests == 0 }, func() {}); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// await runs take once free holds, or returns ctx's error when ctx ends before.
// Both run under mu.
func (g *groupGate) await(ctx context.Context, free func() bool, take func()) error {
	for {
		g.mu.Lock()
		if free() {
			take()
			g.mu.Unlock()
			return nil
		}
		if g.moved == nil {
			g.moved = make(chan struct{})
		}
		moved := g.moved
		g.mu.Unlock()
		select {
		case <-moved:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// end runs do under mu and wakes who waits.
func (g *groupGate) end(do func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	do()
	if g.moved != nil {
		close(g.moved)
		g.moved = nil
	}
}
