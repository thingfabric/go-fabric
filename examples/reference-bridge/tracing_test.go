// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/node"
)

// TestTraceLogFlag: without --trace-log the node has no tracer; with it,
// an ended span is a "span" record on the daemon's logger at debug level.
func TestTraceLogFlag(t *testing.T) {
	t.Parallel()
	var off node.Config
	applyTracing(&off, false, slog.Default())
	if off.Tracer != nil {
		t.Fatalf("tracer %T without --trace-log", off.Tracer)
	}

	var buf bytes.Buffer
	var on node.Config
	applyTracing(&on, true, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if on.Tracer == nil {
		t.Fatal("no tracer with --trace-log")
	}
	_, span := on.Tracer.StartSpan(context.Background(), contract.SpanIMInvoke, contract.SpanStart{Kind: contract.SpanServer})
	span.End()
	if out := buf.String(); !strings.Contains(out, "level=DEBUG msg=span") || !strings.Contains(out, "name="+contract.SpanIMInvoke) {
		t.Fatalf("log %q, want a debug span record of %s", out, contract.SpanIMInvoke)
	}
}
