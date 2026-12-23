// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
)

// TestServedSpanEndsOnPanic: the served span [Server.handle] defers the
// abandon of ends failed with tracing.ErrPanicked when the serving
// panics, the panic going on, and is not ended a second time after
// [served.end] (review #812 L1).
func TestServedSpanEndsOnPanic(t *testing.T) {
	rec := tracetest.New(t)
	port := tracing.New(rec)
	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recovered %v, want the serving's panic", r)
			}
		}()
		var tr served
		defer tr.abandon()
		tr.ctx, tr.sp = port.Start(context.Background(), contract.SpanIMInvoke, contract.SpanServer)
		panic("boom")
	}()
	func() {
		var tr served
		defer tr.abandon()
		tr.ctx, tr.sp = port.Start(context.Background(), contract.SpanIMRead, contract.SpanServer)
		tr.end(contract.StatusSuccess)
	}()
	rec.RequireEnded(t)
	if s := rec.Named(contract.SpanIMInvoke); len(s) != 1 || !errors.Is(s[0].Err, tracing.ErrPanicked) {
		t.Errorf("panicked spans %+v, want one failed with ErrPanicked", s)
	}
	if s := rec.Named(contract.SpanIMRead); len(s) != 1 || s[0].Err != nil {
		t.Errorf("served spans %+v, want one without failure", s)
	}
}
