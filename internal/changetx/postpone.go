// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetx

import (
	"context"
	"slices"
	"sync"
)

// postponedKey carries the [postponed] of a context.
type postponedKey struct{}

// ModuleRequestKey marks postponedKey (internal/hostcall.RequestKey): what a host
// sets on its own account is told at once, whichever context it uses.
func (postponedKey) ModuleRequestKey() {}

// postponed are the servers whose changes wait for one tell.
type postponed struct {
	mu     sync.Mutex
	paused []*Changes
	told   bool
}

// Postpone is a [Pause] of every server that changes under the context it returns,
// from its first such change until tell: for an act on many servers with a step
// behind it that must not wait for a listener. tell, called once, tells what they
// queued, server by server in the order of their first change. A server that
// changes nothing under the context is not paused; one that is told by other means
// than [Changes], a host's own, does not wait.
func Postpone(ctx context.Context) (held context.Context, tell func()) {
	p := &postponed{}
	return context.WithValue(ctx, postponedKey{}, p), p.tell
}

// postpone pauses c when ctx has a [Postpone] whose tell is still to come.
func postpone(ctx context.Context, c *Changes) {
	if ctx == nil {
		return
	}
	p, _ := ctx.Value(postponedKey{}).(*postponed)
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.told || slices.Contains(p.paused, c) {
		return
	}
	c.queue.Hold()
	p.paused = append(p.paused, c)
}

// tell lets every server go before it tells the first: a listener of one that
// blocks holds no other's queue.
func (p *postponed) tell() {
	p.mu.Lock()
	paused := p.paused
	p.paused, p.told = nil, true
	for _, c := range paused {
		c.queue.Release()
	}
	p.mu.Unlock()
	for _, c := range paused {
		c.queue.Deliver(false)
	}
}
