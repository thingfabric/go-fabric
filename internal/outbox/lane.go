// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package outbox

import (
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/observe"
)

// LaneBound is how many events wait for a listener that is late.
const LaneBound = 1024

// Lane tells one listener the events of an owner that tells several, so that one
// whose callback does not return holds up itself alone. An event is told when
// [Lane.Tell] returns, as if the owner had called the listener, unless the callback
// takes longer than Patience: from then on the events wait here, in their order, and
// the callback's goroutine tells them once it returned. Set the fields before the
// first Tell; a Lane is not copied.
type Lane[T any] struct {
	// Listener is the callback; it runs on a goroutine of its own.
	Listener func(T)
	// Patience is how long an event's Tell waits for it.
	Patience time.Duration
	// Event names what is told, in the log.
	Event string
	// Fold makes one event of two, the newest that waits and the next, once
	// [LaneBound] wait. Without it the oldest is dropped then.
	Fold func(older, newer T) T
	// Log has f log for the event v: at once, or when the logger is known.
	Log func(v T, f func(*slog.Logger))

	mu      sync.Mutex
	waiting []T
	// late are the callbacks that run past their Tell; catchingUp: one of them
	// tells what waits.
	late       int
	catchingUp bool
	dropped    bool // since something waits
	closed     bool
}

// Tell tells the listener v, or leaves it waiting. A panic of a callback that
// returns in time is raised here; a later one is logged.
func (l *Lane[T]) Tell(v T) {
	l.mu.Lock()
	if l.behindLocked() {
		l.waitLocked(v)
		l.mu.Unlock()
		return
	}
	l.mu.Unlock()

	var returned, late bool // guarded by l.mu
	done := make(chan *observe.Panic, 1)
	go func() {
		var p *observe.Panic
		defer func() { // also when the callback ends its goroutine
			l.mu.Lock()
			returned = true
			wasLate := late
			l.mu.Unlock()
			if !wasLate {
				done <- p
				return
			}
			l.logPanic(v, p)
			l.catchUp()
		}()
		p = observe.Catch(func() { l.Listener(v) })
	}()
	// Real time: what is waited for is code that runs, whatever its host's clock says.
	patience := clock.System{}.NewTimer(l.Patience)
	defer patience.Stop()
	select {
	case p := <-done:
		p.Raise()
		return
	case <-patience.C():
	}
	l.mu.Lock()
	if returned {
		l.mu.Unlock()
		(<-done).Raise()
		return
	}
	late = true
	l.late++
	l.mu.Unlock()
	l.Log(v, func(log *slog.Logger) {
		log.Warn("matter.callbacks.late", slog.String("event", l.Event), slog.Duration("after", l.Patience))
	})
}

// Close drops what waits and lets nothing wait any more; a callback that runs is not
// waited for. An event whose telling began before the listener was removed may still
// reach one that is not late.
func (l *Lane[T]) Close() {
	l.mu.Lock()
	l.closed, l.waiting = true, nil
	l.mu.Unlock()
}

func (l *Lane[T]) behindLocked() bool { return l.late > 0 || l.catchingUp }

// waitLocked keeps v for [Lane.catchUp].
func (l *Lane[T]) waitLocked(v T) {
	switch last := len(l.waiting) - 1; {
	case l.closed:
		return
	case len(l.waiting) < LaneBound:
	case l.Fold != nil:
		l.waiting[last] = l.Fold(l.waiting[last], v)
		return
	default:
		clear(l.waiting[:1])
		l.waiting = l.waiting[1:]
		if !l.dropped {
			l.dropped = true
			l.Log(v, func(log *slog.Logger) {
				log.Warn("matter.callbacks.dropped", slog.String("event", l.Event), slog.Int("max", LaneBound))
			})
		}
	}
	l.waiting = append(l.waiting, v)
}

// catchUp ends one late callback; the last one tells what waits.
func (l *Lane[T]) catchUp() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.late--
	if l.behindLocked() {
		return
	}
	l.catchingUp = true
	for len(l.waiting) > 0 {
		v := l.waiting[0]
		clear(l.waiting[:1])
		l.waiting = l.waiting[1:]
		l.mu.Unlock()
		l.logPanic(v, observe.Catch(func() { l.Listener(v) }))
		l.mu.Lock()
	}
	l.catchingUp, l.dropped, l.waiting = false, false, nil
}

func (l *Lane[T]) logPanic(v T, p *observe.Panic) {
	if p == nil {
		return
	}
	l.Log(v, func(log *slog.Logger) { p.Log(log, "matter.callbacks.panic", l.Event) })
}
