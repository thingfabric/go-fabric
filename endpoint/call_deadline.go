// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// callDeadlines gives a peer's calls their contexts. Such a context is not
// cancelled when the call returns, since the handler may have handed it to work
// that goes on, and nothing says whether it did. So the calls that begin within
// [callTurn] of one another share one deadline: what is left of a call that returned
// is a part of it, however many calls there are, and the message's context goes with
// the last one that holds the call's.
type callDeadlines struct {
	mu sync.Mutex
	// now is the deadline of the calls that begin now, nil without one.
	now *callDeadline
}

// callDeadline is a context without values that ends [callLimit] after the first of
// its calls began, or with the parent of them all.
type callDeadline struct {
	context.Context
	began time.Duration
	// parent is the Done of the contexts the calls were made under: one with
	// another end has another deadline.
	parent <-chan struct{}
}

// context is ctx for a call that begins now on clk.
func (c *callDeadlines) context(ctx context.Context, clk clock.Clock) context.Context {
	now := clock.MonotonicOf(clk)
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.now
	if d == nil || d.Err() != nil || d.parent != ctx.Done() || now-d.began >= callTurn {
		// Not cancelled: it ends by itself, and no call says that it is the last.
		end, _ := clock.WithTimeout(valueless{ctx}, clk, callLimit)
		d = &callDeadline{Context: end, began: now, parent: ctx.Done()}
		c.now = d
		context.AfterFunc(end, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.now == d {
				c.now = nil
			}
		})
	}
	return callContext{d.Context, ctx}
}

// callContext is the context of one call: the end of the deadline it shares, the
// values of its message.
type callContext struct {
	context.Context
	message context.Context //nolint:containedctx // the values of the message the call is a part of
}

// Value asks the deadline first, which has no value but the one by which package
// context finds the end of a context: what is derived from the call's follows its
// deadline without a goroutine.
func (c callContext) Value(key any) any {
	if v := c.Context.Value(key); v != nil {
		return v
	}
	return c.message.Value(key)
}

// valueless is a context without its values.
type valueless struct{ context.Context }

// Value implements context.Context.
func (valueless) Value(any) any { return nil }

// AfterFunc lets package context follow the end without a goroutine of its own.
func (v valueless) AfterFunc(f func()) (stop func() bool) { return context.AfterFunc(v.Context, f) }
