// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package observe is the one observer form of the module: the host
// callbacks of one event, registered with an `On…(fn) (stop func())`
// method and run in registration order, each guarded so that a panicking
// callback is logged and the others still run (ADR 0025 principles 8 and
// 10).
//
// The form is Go's own, not a mirror of another stack's observable: the
// delivery order, the snapshot an emission delivers to and the panic
// policy are stated here and held by this package's tests.
//
// No type of this package appears in a public signature. A public
// package holds a [Listeners] in an unexported field and offers
// `On…(fn func(T)) (stop func())`, which returns [Listeners.Add]'s stop.
package observe

import (
	"fmt"
	"log/slog"
	"slices"
	"sync"
)

// Listeners are the callbacks of one event, in registration order. The
// zero value is ready for use; a Listeners must not be copied after first
// use. It is safe for concurrent use.
type Listeners[T any] struct {
	mu   sync.Mutex
	list []*func(T)
}

// Add registers fn and returns the function that removes it. stop is
// idempotent and safe to call from any goroutine, a callback of the same
// Listeners included. A nil fn registers nothing and its stop does
// nothing. Registering the same function twice registers it twice; each
// stop removes its own registration.
func (l *Listeners[T]) Add(fn func(T)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	entry := &fn
	l.mu.Lock()
	l.list = append(l.list, entry)
	l.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			l.list = slices.DeleteFunc(l.list, func(e *func(T)) bool { return e == entry })
			l.mu.Unlock()
		})
	}
}

// Emit runs every registered callback with v on the calling goroutine, in
// registration order, each guarded by [Contain] with msg and event. It
// delivers to the callbacks registered when it starts: a callback added
// during the emission is first called by the next one, and a callback
// stopped during it is still called by it if its turn had not come — once
// stop has returned, no Emit that starts afterwards calls it. The lock is
// not held while a callback runs, so a callback may Add, stop or Emit.
func (l *Listeners[T]) Emit(logger *slog.Logger, msg, event string, v T) {
	l.mu.Lock()
	list := slices.Clone(l.list)
	l.mu.Unlock()
	for _, fn := range list {
		Contain(logger, msg, event, func() { (*fn)(v) })
	}
}

// Contain runs fn and recovers a panic it raises, logging it at error
// level under the message msg with the attributes event and panic instead
// of letting it unwind the caller's goroutine. msg is the caller's log
// message (package node logs "node.observer.panic"); a nil logger logs to
// [slog.Default].
func Contain(logger *slog.Logger, msg, event string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			if logger == nil {
				logger = slog.Default()
			}
			logger.Error(msg, slog.String("event", event), slog.String("panic", fmt.Sprint(r)))
		}
	}()
	fn()
}
