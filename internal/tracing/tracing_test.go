// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tracing_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
)

type moduleKey struct{}

func (moduleKey) ModuleRequestKey() {}

// TestOffIsFree (rule T5): without a tracer Start hands back the context
// itself and costs no allocation, the attribute and end calls included.
func TestOffIsFree(t *testing.T) {
	var p tracing.Port
	ctx := context.WithValue(context.Background(), moduleKey{}, 1)
	if p.Enabled() || p.Tracer() != nil {
		t.Fatal("zero port reports a tracer")
	}
	if got, sp := p.Start(ctx, contract.SpanIMInvoke, contract.SpanServer); got != ctx || sp.Active() || sp.Recording() {
		t.Fatal("zero port changed the context or began a span")
	}
	if n := testing.AllocsPerRun(100, func() {
		c, sp := p.Start(ctx, contract.SpanIMInvoke, contract.SpanServer)
		if sp.Recording() {
			sp.SetAttributes(slog.Int(contract.TraceEndpoint, 1))
		}
		sp.Fail(errors.ErrUnsupported)
		sp.End()
		_ = c
	}); n != 0 {
		t.Errorf("off: %v allocations per span, want 0", n)
	}
	if p := tracing.New(nil); p.Enabled() {
		t.Error("New(nil) is enabled")
	}
}

// TestStartChildAndValues: a span begun under another is its child; the
// returned context carries the tracer's span and the module's values.
func TestStartChildAndValues(t *testing.T) {
	t.Parallel()
	r := tracetest.New(t)
	p := tracing.New(r)
	if !p.Enabled() || p.Tracer() != r {
		t.Fatal("port lost its tracer")
	}
	ctx := context.WithValue(context.Background(), moduleKey{}, "subject")
	outer, sp := p.Start(ctx, contract.SpanIMInvoke, contract.SpanServer)
	inner, sp2 := p.Start(outer, contract.SpanClusterInvoke, contract.SpanInternal)
	if outer.Value(moduleKey{}) != "subject" || inner.Value(moduleKey{}) != "subject" {
		t.Error("module value lost under the span")
	}
	if id, ok := tracetest.SpanFromContext(inner); !ok || id != 2 {
		t.Errorf("inner span id = %d %v, want 2", id, ok)
	}
	sp2.SetAttributes(slog.Int(contract.TraceEndpoint, 1))
	sp2.AddEvent(contract.SpanEventRetransmit)
	sp2.Fail(nil) // dropped by the module side
	sp2.End()
	sp.Fail(errors.ErrUnsupported)
	sp.End()
	r.RequireEnded(t)
	spans := r.Spans()
	if len(spans) != 2 || spans[1].Parent != 1 || spans[0].Kind != contract.SpanServer {
		t.Fatalf("spans = %+v", spans)
	}
	if spans[1].Err != nil || !errors.Is(spans[0].Err, errors.ErrUnsupported) {
		t.Errorf("errors = %v, %v", spans[1].Err, spans[0].Err)
	}
	if v := spans[1].Attrs[contract.TraceEndpoint]; v.Int64() != 1 {
		t.Errorf("endpoint attr = %v", v)
	}
}

// TestHostileTracerChangesNothing (rule T2): a tracer handing back
// Background, a cancelled context, nil or a forged module value neither
// cancels the module's work nor changes a module value.
func TestHostileTracerChangesNothing(t *testing.T) {
	t.Parallel()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, ret := range map[string]func(module, withSpan context.Context) context.Context{
		"background": func(context.Context, context.Context) context.Context { return context.Background() },
		"cancelled":  func(context.Context, context.Context) context.Context { return cancelled },
		"nil":        func(context.Context, context.Context) context.Context { return nil },
		"forged": func(_, withSpan context.Context) context.Context {
			return context.WithValue(withSpan, moduleKey{}, "forged")
		},
	} {
		r := tracetest.New(t)
		r.Return = ret
		ctx := context.WithValue(context.Background(), moduleKey{}, "subject")
		got, sp := tracing.New(r).Start(ctx, contract.SpanIMRead, contract.SpanServer)
		if got.Value(moduleKey{}) != "subject" {
			t.Errorf("%s: module value = %v", name, got.Value(moduleKey{}))
		}
		if got.Err() != nil {
			t.Errorf("%s: Err = %v", name, got.Err())
		}
		sp.End()
	}
}

// TestSpanOnAnEnteredContextStaysEntered: Enter sees through the span
// (rule T3 with hostcall).
func TestSpanOnAnEnteredContextStaysEntered(t *testing.T) {
	t.Parallel()
	r := tracetest.New(t)
	entered := hostcall.Enter(context.WithValue(context.Background(), moduleKey{}, "subject"))
	ctx, sp := tracing.New(r).Start(entered, contract.SpanClusterWrite, contract.SpanInternal)
	defer sp.End()
	if hostcall.Enter(ctx) != ctx {
		t.Error("Enter wrapped a traced entered context again")
	}
	if _, ok := tracetest.SpanFromContext(hostcall.Enter(ctx)); !ok {
		t.Error("the span did not pass Enter")
	}
	noReq, sp2 := tracing.New(r).Start(hostcall.NoRequest(), contract.SpanIMReport, contract.SpanClient)
	defer sp2.End()
	if !hostcall.IsNoRequest(hostcall.Enter(noReq)) {
		t.Error("a span on NoRequest lost the mark through Enter")
	}
}

// TestLinks: the links reach the tracer; one without a span is skipped.
func TestLinks(t *testing.T) {
	t.Parallel()
	r := tracetest.New(t)
	p := tracing.New(r)
	a, spA := p.Start(context.Background(), contract.SpanIMInvoke, contract.SpanServer)
	spA.End()
	_, sp := p.Start(context.Background(), contract.SpanIMReport, contract.SpanClient, a, context.Background())
	sp.End()
	if got := r.Named(contract.SpanIMReport); len(got) != 1 || len(got[0].Links) != 1 || got[0].Links[0] != 1 {
		t.Errorf("report links = %+v", got)
	}
}

// TestEndOnPanic: the deferred EndOnPanic ends a span a panic kept from
// ending as failed with ErrPanicked and lets the panic go on; once the
// caller ended and cleared the span it ends nothing; off it allocates
// nothing.
func TestEndOnPanic(t *testing.T) {
	rec := tracetest.New(t)
	p := tracing.New(rec)
	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recovered %v, want the work's panic", r)
			}
		}()
		_, sp := p.Start(context.Background(), contract.SpanIMInvoke, contract.SpanInternal)
		defer tracing.EndOnPanic(&sp)
		panic("boom")
	}()
	func() {
		_, sp := p.Start(context.Background(), contract.SpanIMRead, contract.SpanInternal)
		defer tracing.EndOnPanic(&sp)
		sp.End()
		sp = tracing.Span{}
	}()
	rec.RequireEnded(t)
	if s := rec.Named(contract.SpanIMInvoke); len(s) != 1 || !errors.Is(s[0].Err, tracing.ErrPanicked) {
		t.Errorf("panicked spans %+v, want one failed with ErrPanicked", s)
	}
	if s := rec.Named(contract.SpanIMRead); len(s) != 1 || s[0].Err != nil {
		t.Errorf("ended spans %+v, want one without failure", s)
	}
	var off tracing.Port
	if n := testing.AllocsPerRun(100, func() {
		_, sp := off.Start(context.Background(), contract.SpanIMRead, contract.SpanInternal)
		defer tracing.EndOnPanic(&sp)
		sp.End()
		sp = tracing.Span{}
	}); n != 0 {
		t.Errorf("EndOnPanic off allocates %v times, want 0", n)
	}
}
