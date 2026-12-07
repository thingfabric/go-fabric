// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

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
	"fmt"
	"sync"
)

// Life is a server's own context and the goroutines started under it. The
// zero value is ready for use and arms its context on first use, so a
// server works before its MatterStart — a host or a test that calls it
// without a bridge. Close ends the context and waits; the next use arms a
// new one, so Close and Start repeat. A Life must not be copied after first
// use. It is safe for concurrent use.
type Life struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	wg     *sync.WaitGroup
}

// armLocked arms a context when none is armed. l.mu is held.
func (l *Life) armLocked() {
	if l.ctx == nil {
		l.ctx, l.cancel = context.WithCancel(context.Background())
		l.wg = &sync.WaitGroup{}
	}
}

// Start arms the context; it is a no-op while one is armed.
func (l *Life) Start() {
	l.mu.Lock()
	l.armLocked()
	l.mu.Unlock()
}

// Detach returns a context with ctx's values and the server's lifetime:
// it ends when the server's context does — at [Life.Close] — or when the
// returned cancel is called, whichever comes first, and not when ctx does.
// It is the context of work that outlives the request behind ctx.
func (l *Life) Detach(ctx context.Context) (context.Context, context.CancelFunc) {
	l.mu.Lock()
	l.armLocked()
	life := l.ctx
	l.mu.Unlock()
	detached, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(life, cancel)
	return detached, func() {
		stop()
		cancel()
	}
}

// Go runs fn on a goroutine that [Life.Close] waits for.
func (l *Life) Go(fn func()) {
	l.mu.Lock()
	l.armLocked()
	wg := l.wg
	wg.Add(1)
	l.mu.Unlock()
	go func() {
		defer wg.Done()
		fn()
	}()
}

// Wait waits for the goroutines started so far to return, without ending
// the context, until ctx is done; it returns ctx's error then.
func (l *Life) Wait(ctx context.Context) error {
	l.mu.Lock()
	wg := l.wg
	l.mu.Unlock()
	return wait(ctx, wg)
}

// Close ends the server's context — every context [Life.Detach] returned
// with it — and waits for the goroutines started under it until ctx is
// done. It returns an error wrapping ctx's when the wait did not finish.
// A Life that is not armed closes at once; the next use arms a new one.
func (l *Life) Close(ctx context.Context) error {
	l.mu.Lock()
	cancel, wg := l.cancel, l.wg
	l.ctx, l.cancel, l.wg = nil, nil, nil
	l.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	if err := wait(ctx, wg); err != nil {
		return fmt.Errorf("serverlife: background work still running: %w", err)
	}
	return nil
}

func wait(ctx context.Context, wg *sync.WaitGroup) error {
	if wg == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
