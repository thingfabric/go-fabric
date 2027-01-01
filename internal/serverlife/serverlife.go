// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package serverlife is the background work one cluster server owns: a
// context of the server's own, which the work a command starts after its
// answer runs under, and the goroutines that run it. A server holds a
// [Life] and implements contract.Lifecycle with it: MatterStart arms the
// context ([Life.Start]), MatterClose cancels it and waits for the
// goroutines ([Life.Close]).
//
// No type of this package appears in a public signature.
package serverlife

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// ErrClosed is [Life.Go]'s answer after [Life.Close] and before the next
// [Life.Start]: the work is not started.
var ErrClosed = errors.New("serverlife: closed")

// Life is a server's own context and the goroutines started under it. The
// zero value is ready for use and arms its context on first use, so a
// server works before its MatterStart — a host or a test that calls it
// without a bridge. Close ends the context and waits; the Life stays
// closed until Start arms it again — [Life.Go] refuses then and
// [Life.Detach] returns an ended context — so no work starts that no
// Close waits for. A Life must not be copied after first use. It is safe
// for concurrent use.
type Life struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	// work counts the goroutines started under the armed context, or after a
	// Close those it left running.
	work *generation
	// closed is set by Close and cleared by Start.
	closed bool
}

// generation is the work of one armed context: the goroutines running
// and, while any runs, a channel closed when the last one returned. Both
// are guarded by the Life's mu.
type generation struct {
	running int
	idle    chan struct{}
}

// armLocked arms a context when none is armed. l.mu is held, and the Life
// is not closed.
func (l *Life) armLocked() {
	if l.ctx == nil {
		l.ctx, l.cancel = context.WithCancel(context.Background())
		l.work = &generation{}
	}
}

// Start arms the context, also after [Life.Close]; it is a no-op while
// one is armed.
func (l *Life) Start() {
	l.mu.Lock()
	l.closed = false
	l.armLocked()
	l.mu.Unlock()
}

// Detach returns a context with ctx's values and the server's lifetime:
// it ends when the server's context does — at [Life.Close] — or when the
// returned cancel is called, whichever comes first, and not when ctx does.
// It is the context of work that outlives the request behind ctx. After
// Close and before the next Start it is ended already.
func (l *Life) Detach(ctx context.Context) (context.Context, context.CancelFunc) {
	detached, cancel := context.WithCancel(context.WithoutCancel(ctx))
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		cancel()
		return detached, cancel
	}
	l.armLocked()
	life := l.ctx
	l.mu.Unlock()
	stop := context.AfterFunc(life, cancel)
	return detached, func() {
		stop()
		cancel()
	}
}

// Go runs fn on a goroutine that [Life.Close] and [Life.Wait] wait for.
// After Close and before the next Start it runs nothing and returns
// [ErrClosed]: the caller ends the work as Close would have.
func (l *Life) Go(fn func()) error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return ErrClosed
	}
	l.armLocked()
	g := l.work
	g.running++
	if g.idle == nil {
		g.idle = make(chan struct{})
	}
	l.mu.Unlock()
	go func() {
		defer func() {
			l.mu.Lock()
			g.running--
			if g.running == 0 {
				close(g.idle)
				g.idle = nil
			}
			l.mu.Unlock()
		}()
		fn()
	}()
	return nil
}

// Wait waits, without ending the context, until no goroutine started
// under it runs — one that [Life.Go] starts meanwhile is waited for too —
// or until ctx is done; it returns ctx's error then.
func (l *Life) Wait(ctx context.Context) error {
	l.mu.Lock()
	var idle chan struct{}
	if l.work != nil {
		idle = l.work.idle
	}
	l.mu.Unlock()
	return wait(ctx, idle)
}

// Close ends the server's context — every context [Life.Detach] returned
// with it — and waits for the goroutines started under it until ctx is
// done. It returns an error wrapping ctx's when the wait did not finish.
// The Life stays closed until [Life.Start]; one that is not armed closes
// at once, and a Close after one that did not finish waits for the same work
// again.
func (l *Life) Close(ctx context.Context) error {
	l.mu.Lock()
	cancel := l.cancel
	var idle chan struct{}
	if l.work != nil {
		idle = l.work.idle
	}
	l.ctx, l.cancel, l.closed = nil, nil, true
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if err := wait(ctx, idle); err != nil {
		return fmt.Errorf("serverlife: background work still running: %w", err)
	}
	return nil
}

// wait waits for idle to close, nil for no work running, until ctx is
// done.
func wait(ctx context.Context, idle <-chan struct{}) error {
	if idle == nil {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
