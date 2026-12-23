// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package tracing is the module's side of the tracing port
// ([contract.Tracer], concept v16): a [Port] each component holds, which
// costs a nil check and nothing else when no tracer is attached (rule T5),
// and the context rule of every span it begins (rule T2): of the context
// the tracer hands back only the values count, and a module request value
// is always the module's ([hostcall.WithHostValues]).
//
// The package names no span and no attribute of its own; the names are
// contract's, and the place each span begins is the component's.
package tracing

import (
	"context"
	"errors"
	"log/slog"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// Port is a component's tracer. The zero value traces nothing.
type Port struct{ t contract.Tracer }

// New returns the port of t; a nil t is the zero port.
func New(t contract.Tracer) Port { return Port{t: t} }

// Enabled reports whether a tracer is attached.
func (p Port) Enabled() bool { return p.t != nil }

// Tracer returns the attached tracer, nil when none is: for a component
// that hands the port on to one it builds.
func (p Port) Tracer() contract.Tracer { return p.t }

// Start begins the span name of kind kind as the child of the span ctx
// carries, links naming the contexts whose spans caused it.
//
// Every call into the tracer, here and on [Span], is guarded: a panic in
// it is recovered, the span it concerns is dropped or left as the tracer
// left it, and the module's work goes on unchanged (rule T1).
//
// Without a tracer it returns ctx itself and the zero [Span]: no
// allocation. With one, the returned context is ctx with the tracer's
// values over it ([hostcall.WithHostValues]): ctx's cancellation,
// deadline and module request values, the tracer's span.
func (p Port) Start(ctx context.Context, name string, kind contract.SpanKind, links ...context.Context) (context.Context, Span) {
	if p.t == nil {
		return ctx, Span{}
	}
	host, s, ok := p.start(ctx, name, kind, links)
	if !ok {
		return ctx, Span{}
	}
	return hostcall.WithHostValues(ctx, host), Span{s: s}
}

// start calls the tracer; a panic in it is recovered and begins no span
// (rule T1: a faulty tracer must not abort the module's work or leave a
// lock of the caller held — review Fable F1).
func (p Port) start(ctx context.Context, name string, kind contract.SpanKind, links []context.Context) (host context.Context, s contract.Span, ok bool) {
	defer func() {
		if recover() != nil {
			host, s, ok = nil, nil, false
		}
	}()
	host, s = p.t.StartSpan(ctx, name, contract.SpanStart{Kind: kind, Links: links})
	return host, s, s != nil
}

// guard recovers a panic of the tracer's span; deferred by every method
// that calls it.
func guard() { _ = recover() }

// Span is a span the module began, or the zero Span when none was: every
// method of the zero Span does nothing, Recording reports false.
type Span struct{ s contract.Span }

// Recording reports whether the span records attributes; the module
// builds them only when it does.
func (s Span) Recording() (rec bool) {
	if s.s == nil {
		return false
	}
	defer guard()
	return s.s.Recording()
}

// SetAttributes sets attributes on a recording span.
func (s Span) SetAttributes(attrs ...slog.Attr) {
	if s.s != nil {
		defer guard()
		s.s.SetAttributes(attrs...)
	}
}

// AddEvent records the event name on a recording span.
func (s Span) AddEvent(name string, attrs ...slog.Attr) {
	if s.s != nil {
		defer guard()
		s.s.AddEvent(name, attrs...)
	}
}

// Fail marks the span as failed with err; a nil err does nothing. An
// address in err's text is replaced by "<addr>" (rule T6); the value the
// tracer gets unwraps to err.
func (s Span) Fail(err error) {
	if s.s != nil && err != nil {
		defer guard()
		s.s.Fail(redactErr(err))
	}
}

// End ends the span.
func (s Span) End() {
	if s.s != nil {
		defer guard()
		s.s.End()
	}
}

// Active reports whether a span was begun: the zero Span is not.
func (s Span) Active() bool { return s.s != nil }

// ErrPanicked fails a span whose work panicked; the panic goes on.
var ErrPanicked = errors.New("tracing: the traced work panicked")

// EndOnPanic ends the span *s still holds as failed with [ErrPanicked]
// and clears *s. Deferred right after Start by a caller that ends the span
// itself and then clears its variable (*s = Span{}), it ends the span a
// panic kept from ending (rule T5: every span ends on every path). It
// recovers nothing: the panic goes on unchanged (rule T1).
func EndOnPanic(s *Span) {
	if s.s == nil {
		return
	}
	sp := *s
	*s = Span{}
	sp.Fail(ErrPanicked)
	sp.End()
}
