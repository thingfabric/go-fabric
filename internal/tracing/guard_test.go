// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tracing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// panicky panics in every call it is told to.
type panicky struct {
	start bool
	got   error
}

func (p *panicky) StartSpan(ctx context.Context, _ string, _ contract.SpanStart) (context.Context, contract.Span) {
	if p.start {
		panic("tracer")
	}
	return ctx, p
}
func (p *panicky) Recording() bool               { panic("recording") }
func (p *panicky) SetAttributes(...slog.Attr)    { panic("attrs") }
func (p *panicky) AddEvent(string, ...slog.Attr) { panic("event") }
func (p *panicky) Fail(err error)                { p.got = err; panic("fail") }
func (p *panicky) End()                          { panic("end") }

// TestATracerPanicIsRecovered (review Fable F1): a panic in any call
// into the tracer neither reaches the module nor begins a span.
func TestATracerPanicIsRecovered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	got, sp := New(&panicky{start: true}).Start(ctx, contract.SpanIMRead, contract.SpanServer)
	if got != ctx || sp.Active() {
		t.Fatal("a panicking StartSpan began a span")
	}
	p := &panicky{}
	_, sp = New(p).Start(ctx, contract.SpanIMRead, contract.SpanServer)
	if !sp.Active() {
		t.Fatal("no span")
	}
	if sp.Recording() {
		t.Error("a panicking Recording reports true")
	}
	sp.SetAttributes(slog.Int(contract.TraceEndpoint, 1))
	sp.AddEvent(contract.SpanEventSigma1)
	sp.Fail(errors.ErrUnsupported)
	sp.End()
	if !errors.Is(p.got, errors.ErrUnsupported) {
		t.Errorf("Fail got %v", p.got)
	}
}

// nilSpan returns no span.
type nilSpan struct{}

func (nilSpan) StartSpan(ctx context.Context, _ string, _ contract.SpanStart) (context.Context, contract.Span) {
	return context.WithValue(ctx, struct{ k int }{}, 1), nil
}

// TestANilSpanIsNoSpan: a tracer returning a nil span begins none.
func TestANilSpanIsNoSpan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if got, sp := New(nilSpan{}).Start(ctx, contract.SpanIMRead, contract.SpanServer); got != ctx || sp.Active() {
		t.Error("a nil span began a span")
	}
}

// TestFailRedactsAddresses (review Fable F3, rule T6): a send error that
// names its destination reaches the tracer without the address, and
// still unwraps to the module's error.
func TestFailRedactsAddresses(t *testing.T) {
	t.Parallel()
	inner := errors.New("sendto: no route to host")
	for in, want := range map[string]string{
		"udp: write [fe80::1%en0]:5540: %w":    "udp: write <addr>: sendto: no route to host",
		"udp: write 192.168.1.7:5540: %w":      "udp: write <addr>: sendto: no route to host",
		"tcp: dial [2001:db8::1]:5540: %w":     "tcp: dial <addr>: sendto: no route to host",
		"peer fd00::12 lost: %w":               "peer <addr> lost: sendto: no route to host",
		"udp: write [not-an-addr]: %w":         "udp: write [not-an-addr]: sendto: no route to host",
		"im: status 0x01: at 10:30: %w":        "im: status 0x01: at 10:30: sendto: no route to host",
		"secure channel: session 12 ended: %w": "secure channel: session 12 ended: sendto: no route to host",
	} {
		err := fmt.Errorf("%s: %w", in[:len(in)-len(": %w")], inner)
		got := redactErr(err)
		if got.Error() != want {
			t.Errorf("%q: got %q, want %q", in, got.Error(), want)
		}
		if !errors.Is(got, inner) {
			t.Errorf("%q: the redacted error lost the module's", in)
		}
	}
	plain := errors.New("no address")
	if got := redactErr(plain); got != plain { //nolint:errorlint // identity: the error is not wrapped
		t.Error("an address-free error was wrapped")
	}
}
