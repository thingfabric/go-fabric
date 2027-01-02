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
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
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
	for _, fn := range l.snapshot() {
		Contain(logger, msg, event, func() { (*fn)(v) })
	}
}

// snapshot are the callbacks an emission that starts now delivers to.
func (l *Listeners[T]) snapshot() []*func(T) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.list)
}

// Len is the number of registered callbacks: an owner that builds an event
// only for someone asks it first.
func (l *Listeners[T]) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.list)
}

// ContextListeners are [Listeners] whose callbacks take the context of the
// event first. The event has happened when they run, so they get its
// context without its cancellation and deadline: its values alone. The
// zero value is ready for use; it must not be copied after first use and is
// safe for concurrent use.
type ContextListeners[T any] struct {
	l Listeners[contextValue[T]]
}

type contextValue[T any] struct {
	ctx context.Context //nolint:containedctx // the event's, for the length of one Emit
	v   T
}

// emission is one Emit without a logger of its own: a callback that knows
// one names it ([LogTo]).
type emission struct {
	mu     sync.Mutex
	logger *slog.Logger
	// pending are the lines that wait for the logger until every callback has run.
	pending []func(*slog.Logger)
	over    bool
}

// log has f log, once the emission is over.
func (e *emission) log(f func(*slog.Logger)) {
	e.mu.Lock()
	if !e.over {
		e.pending = append(e.pending, f)
		e.mu.Unlock()
		return
	}
	logger := e.logger
	e.mu.Unlock()
	f(orDefault(logger))
}

func (e *emission) end() {
	e.mu.Lock()
	e.over = true
	pending, logger := e.pending, e.logger
	e.pending = nil
	e.mu.Unlock()
	for _, f := range pending {
		f(orDefault(logger))
	}
}

func orDefault(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return slog.Default()
	}
	return logger
}

type emissionKey struct{}

// ModuleRequestKey marks the key as the module's (internal/hostcall).
func (emissionKey) ModuleRequestKey() {}

// LogTo names the logger the panics of the emission are logged to whose
// callback runs under ctx, for an emitter that has none: a cluster server
// knows no logger, the bridge that serves it and listens to it does. The
// first one named counts. Under any other context it does nothing. Call it
// in the callback, on its goroutine.
func LogTo(ctx context.Context, logger *slog.Logger) {
	if e, ok := ctx.Value(emissionKey{}).(*emission); ok {
		e.mu.Lock()
		if e.logger == nil {
			e.logger = logger
		}
		e.mu.Unlock()
	}
}

// Log has f log to the logger of the emission whose callback runs under ctx
// ([LogTo]), when every callback had its turn to name it; under another context at
// once, as for an emission no logger was named for.
func Log(ctx context.Context, f func(*slog.Logger)) {
	e, ok := ctx.Value(emissionKey{}).(*emission)
	if !ok {
		e = &emission{over: true}
	}
	e.log(f)
}

// Add is [Listeners.Add].
func (l *ContextListeners[T]) Add(fn func(context.Context, T)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.l.Add(func(e contextValue[T]) { fn(e.ctx, e.v) })
}

// Emit is [Listeners.Emit] with the event's context; a nil ctx is
// [context.Background]. Without a logger a panic is logged once every
// callback has run, to the logger one of them named with [LogTo].
//
//nolint:contextcheck // a nil ctx is the background one; any other is inherited, its cancellation stripped
func (l *ContextListeners[T]) Emit(ctx context.Context, logger *slog.Logger, msg, event string, v T) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithoutCancel(ctx)
	if logger != nil {
		l.l.Emit(logger, msg, event, contextValue[T]{ctx: ctx, v: v})
		return
	}
	e := &emission{}
	value := contextValue[T]{ctx: context.WithValue(ctx, emissionKey{}, e), v: v}
	defer e.end()
	for _, fn := range l.l.snapshot() {
		if p := Catch(func() { (*fn)(value) }); p != nil {
			e.log(func(logger *slog.Logger) { p.Log(logger, msg, event) })
		}
	}
}

// Contain runs fn and recovers a panic it raises, logging it at error
// level under the message msg with the attributes event, panic and stack
// instead of letting it unwind the caller's goroutine. msg is the caller's
// log message (package node logs "node.observer.panic"); a nil logger logs
// to [slog.Default]. It reports whether fn panicked, for a caller that
// counts.
//
// It is the one guard of host code: an observer's callback, and any
// goroutine of the module's own on which host code or the handling of a
// peer's message runs, where nothing above would recover.
func Contain(logger *slog.Logger, msg, event string, fn func()) (panicked bool) {
	p := Catch(fn)
	if p == nil {
		return false
	}
	p.Log(orDefault(logger), msg, event)
	return true
}

// Contained is fn under [Contain], for a clock to call: a timer's callback
// runs on a goroutine of its own, with nothing above it that recovers.
func Contained(logger *slog.Logger, msg, event string, fn func()) func() {
	return func() { Contain(logger, msg, event, fn) }
}

// Panic is a panic's value and the stack it was raised on.
type Panic struct {
	value any
	stack []byte
}

// Catch runs fn and returns what it panicked with, nil when it returned. What
// [Panic.Raise] raised is the panic it was.
func Catch(fn func()) (p *Panic) {
	defer func() { p = PanicOf(recover()) }()
	fn()
	return nil
}

// PanicOf is the panic recovered is the value of, nil for nil: for a deferred function
// that recovers itself, called there, so that the stack is the panic's.
func PanicOf(recovered any) *Panic {
	switch v := recovered.(type) {
	case nil:
		return nil
	case *Panic:
		return v
	default:
		return &Panic{value: v, stack: debug.Stack()}
	}
}

// Err is p as an error that carries it ([Raise]).
func (p *Panic) Err() error { return panicError{p} }

// Raise panics with p on another goroutine than the one that caught it; for nil it
// does nothing.
func (p *Panic) Raise() {
	if p != nil {
		panic(p)
	}
}

// Caught runs fn and returns its error, a panic as an error that carries it: for a
// caller that first undoes what it did for the call, as after any error, and then lets
// the panic go on ([Raise]).
func Caught(fn func() error) (err error) {
	if p := Catch(func() { err = fn() }); p != nil {
		return p.Err()
	}
	return err
}

// Raise panics with the panic err carries ([Caught]); without one it does nothing.
func Raise(err error) { PanicIn(err).Raise() }

// PanicIn is the panic err carries ([Caught]), nil without one.
func PanicIn(err error) *Panic {
	if p, ok := errors.AsType[panicError](err); ok {
		return p.Panic
	}
	return nil
}

// LogPanic logs the panic err carries as [Panic.Log] does, for a caller whose outcome
// stands whatever the host's code did; without one it does nothing. A nil logger is
// [slog.Default].
func LogPanic(logger *slog.Logger, msg, event string, err error) {
	if p := PanicIn(err); p != nil {
		p.Log(orDefault(logger), msg, event)
	}
}

// Panicked reports whether err carries a panic.
func Panicked(err error) bool { return PanicIn(err) != nil }

// panicError is a panic on its way through code that answers errors.
type panicError struct{ *Panic }

func (e panicError) Error() string { return "observe: the host's code panicked: " + e.String() }

// String is the panic's value, for a reader that recovered it itself.
func (p *Panic) String() string { return fmt.Sprint(p.value) }

// Log logs p as [Contain] does.
func (p *Panic) Log(logger *slog.Logger, msg, event string) {
	logger.Error(msg, slog.String("event", event), slog.String("panic", p.String()), slog.String("stack", string(p.stack)))
}
