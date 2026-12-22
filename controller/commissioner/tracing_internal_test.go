// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
)

// TestFlowTracing: every step the flow starts is a
// matter.commissioning.step under the flow's context, in execution order,
// with its number, its name and its result (concept v16 §E); a failed
// step fails its span with the step's error — the recoverable one the
// flow continues after too — a failed step without an error only says
// so in its result, and a step the flow never starts has no span. Every
// span ends, the one of a Stop step included.
func TestFlowTracing(t *testing.T) {
	t.Parallel()
	rec := tracetest.New(t)
	dev := &failsafeDevice{}
	f, _ := newTestFlow(t, dev.handle)
	f.c.trace = tracing.New(rec)
	var parents []int
	f.opts.Progress = func(ctx context.Context, s Step) {
		id, _ := tracetest.SpanFromContext(ctx)
		parents = append(parents, id)
	}
	recoverable := newError(errRecoverable, "continue", nil)
	status := &interaction.StatusError{Status: contract.StatusFailure}
	f.steps = []step{
		{number: 0, sub: 1, name: "ok", run: func(context.Context) (stepResult, error) { return stepSuccess, nil }},
		{number: 8, sub: 2, name: "skip", run: func(context.Context) (stepResult, error) { return stepSkipped, nil }},
		{number: 10, sub: 2, name: "recoverable", run: func(context.Context) (stepResult, error) { return 0, recoverable }},
		{number: 11, sub: 1, name: "failure", run: func(context.Context) (stepResult, error) { return stepFailure, nil }},
		{number: 15, sub: 1, name: "status", run: func(context.Context) (stepResult, error) { return 0, status }},
		{number: 20, sub: 1, name: "never", run: func(context.Context) (stepResult, error) { return stepSuccess, nil }},
	}
	root, rootSpan := tracing.New(rec).Start(context.Background(), contract.SpanCommissioning, contract.SpanInternal)
	err := f.execute(root)
	rootSpan.End()
	if err == nil {
		t.Fatal("the flow succeeded past a terminating status error")
	}
	rec.RequireEnded(t)

	steps := rec.Named(contract.SpanCommissioningStep)
	got := make([]string, 0, len(steps))
	for _, s := range steps {
		got = append(got, fmt.Sprintf("%s %s %s %v", s.Attrs[contract.TraceStep].String(), s.Attrs[contract.TraceName].String(), s.Attrs[contract.TraceResult].String(), s.Err != nil))
		if s.Parent != 1 || s.Kind != contract.SpanInternal {
			t.Errorf("step %s: parent %d kind %v, want the commissioning's span 1, internal", s.Attrs[contract.TraceName], s.Parent, s.Kind)
		}
	}
	want := []string{
		"0.1 ok succeeded false",
		"8.2 skip skipped false",
		"10.2 recoverable failed true",
		"11.1 failure failed false",
		"15.1 status failed true",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("step spans %q,\nwant %q", got, want)
	}
	if !errors.Is(steps[2].Err, recoverable) {
		t.Errorf("recoverable step failed with %v, want %v", steps[2].Err, recoverable)
	}
	if !errors.Is(steps[4].Err, err) {
		t.Errorf("terminating step failed with %v, the flow returned %v", steps[4].Err, err)
	}
	// Progress hears each report under the span of its step: started and
	// ended alike.
	for i, p := range parents {
		if want := steps[i/2].ID; p != want {
			t.Errorf("report %d under span %d, want the step's %d", i, p, want)
		}
	}

	// A Stop step ends the flow and its span, succeeded.
	rec = tracetest.New(t)
	f, _ = newTestFlow(t, dev.handle)
	f.c.trace = tracing.New(rec)
	f.steps = []step{{number: 18, sub: 1, name: "Reconnect", run: func(context.Context) (stepResult, error) { return stepStop, nil }}}
	if err := f.execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec.RequireEnded(t)
	if s := rec.Named(contract.SpanCommissioningStep); len(s) != 1 || s[0].Attrs[contract.TraceResult].String() != "succeeded" || s[0].Err != nil {
		t.Fatalf("stop step spans %+v, want one succeeded", s)
	}
}

// TestStepSpanEndsOnPanic: a step that panics ends its span failed with
// tracing.ErrPanicked, and the panic goes on out of execute unchanged
// (review #812 L1).
func TestStepSpanEndsOnPanic(t *testing.T) {
	dev := &failsafeDevice{}
	rec := tracetest.New(t)
	f, _ := newTestFlow(t, dev.handle)
	f.c.trace = tracing.New(rec)
	f.steps = []step{{number: 10, sub: 1, name: "Boom", run: func(context.Context) (stepResult, error) { panic("boom") }}}
	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recovered %v, want the step's panic", r)
			}
		}()
		_ = f.execute(context.Background())
	}()
	rec.RequireEnded(t)
	if s := rec.Named(contract.SpanCommissioningStep); len(s) != 1 || !errors.Is(s[0].Err, tracing.ErrPanicked) {
		t.Fatalf("step spans %+v, want one failed with ErrPanicked", s)
	}
}

// TestStepSpanOffAllocatesNothing: without a tracer a step's span is the
// nil check alone (concept v16 T5).
func TestStepSpanOffAllocatesNothing(t *testing.T) {
	ctx := context.Background()
	err := errors.New("x")
	if n := testing.AllocsPerRun(100, func() {
		_, sp := startStep(ctx, tracing.Port{}, 10, 1, StepPASE)
		defer tracing.EndOnPanic(&sp)
		endStep(&sp, StepFailed, err)
	}); n != 0 {
		t.Fatalf("a step's span without a tracer allocates %v times, want 0", n)
	}
}
