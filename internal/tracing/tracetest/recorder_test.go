// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tracetest_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
)

// fakeTB records the errors a recorder reports.
type fakeTB struct {
	testing.TB
	errs []string
}

func (f *fakeTB) Helper()                        {}
func (f *fakeTB) Errorf(format string, a ...any) { f.errs = append(f.errs, format) }

// TestRecorderRefusesWhatThePortForbids (rule T6): an unknown name, key
// or event, a nil failure, use after End and a double End are reported.
func TestRecorderRefusesWhatThePortForbids(t *testing.T) {
	t.Parallel()
	tb := &fakeTB{TB: t}
	r := tracetest.New(tb)
	_, sp := r.StartSpan(context.Background(), "matter.unknown", contract.SpanStart{})
	sp.SetAttributes(slog.String("peer", "fe80::1"))
	sp.AddEvent("unknown")
	sp.Fail(nil)
	sp.End()
	sp.End()
	sp.SetAttributes(slog.Int(contract.TraceEndpoint, 1))
	sp.AddEvent(contract.SpanEventSigma1)
	sp.Fail(errors.ErrUnsupported)
	want := []string{"span name", "key", "event", "Fail(nil)", "ended twice", "SetAttributes", "AddEvent", "Fail on span"}
	if len(tb.errs) != len(want) {
		t.Fatalf("errors = %q", tb.errs)
	}
	for i, w := range want {
		if !strings.Contains(tb.errs[i], w) {
			t.Errorf("error %d = %q, want %q", i, tb.errs[i], w)
		}
	}
}

// TestRecorderReads: the readers copy, the open spans are named.
func TestRecorderReads(t *testing.T) {
	t.Parallel()
	r := tracetest.New(t)
	r.NotRecording = true
	ctx, sp := r.StartSpan(context.Background(), contract.SpanCASE, contract.SpanStart{Kind: contract.SpanClient})
	if sp.Recording() {
		t.Error("NotRecording span records")
	}
	_, child := r.StartSpan(ctx, contract.SpanMRPSend, contract.SpanStart{Kind: contract.SpanClient, Links: []context.Context{nil, ctx}})
	child.AddEvent(contract.SpanEventRetransmit, slog.Int(contract.TraceRetransmissions, 1))
	child.End()
	if open := r.Open(); len(open) != 1 || open[0].Name != contract.SpanCASE {
		t.Errorf("open = %+v", open)
	}
	tb := &fakeTB{TB: t}
	r.RequireEnded(tb)
	if len(tb.errs) != 1 {
		t.Errorf("RequireEnded reported %q", tb.errs)
	}
	sp.End()
	got, ok := r.Span(2)
	if !ok || got.Parent != 1 || len(got.Links) != 1 || got.Events[0].Attrs[contract.TraceRetransmissions].Int64() != 1 {
		t.Errorf("span 2 = %+v", got)
	}
	got.Events[0].Attrs[contract.TraceRetransmissions] = slog.IntValue(9)
	if again, _ := r.Span(2); again.Events[0].Attrs[contract.TraceRetransmissions].Int64() != 1 {
		t.Error("Span returned shared state")
	}
	if _, ok := r.Span(0); ok {
		t.Error("Span(0) found a span")
	}
	if _, ok := tracetest.SpanFromContext(context.Background()); ok {
		t.Error("SpanFromContext found a span on Background")
	}
	//nolint:staticcheck // SA1012: nil is the case under test
	if _, ok := tracetest.SpanFromContext(nil); ok {
		t.Error("SpanFromContext found a span on nil")
	}
}
