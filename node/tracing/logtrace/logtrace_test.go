// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package logtrace_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/node/tracing/logtrace"
)

func records(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("record %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// TestSpansAsRecords: a child span, an event, a failure and a link end
// as records with name, kind, duration, parent and attributes.
func TestSpansAsRecords(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	fake := clocktest.New(time.Unix(0, 0))
	tr := logtrace.New(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), logtrace.Options{
		Clock: fake,
	})
	ctx, outer := tr.StartSpan(context.Background(), contract.SpanIMInvoke, contract.SpanStart{Kind: contract.SpanServer})
	if id, ok := logtrace.SpanID(ctx); !ok || id == 0 {
		t.Fatal("no span on the context")
	}
	_, inner := tr.StartSpan(ctx, contract.SpanClusterInvoke, contract.SpanStart{Links: []context.Context{ctx, context.Background()}})
	if !inner.Recording() {
		t.Fatal("enabled logger, span not recording")
	}
	inner.SetAttributes(slog.Int(contract.TraceEndpoint, 1))
	inner.AddEvent(contract.SpanEventRetransmit, slog.Int(contract.TraceRetransmissions, 1))
	inner.Fail(errors.New("boom"))
	fake.Advance(time.Millisecond)
	inner.End()
	inner.End() // a second End writes nothing
	outer.End()

	recs := records(t, &buf)
	if len(recs) != 3 {
		t.Fatalf("records = %v", recs)
	}
	if recs[0]["msg"] != "span event" || recs[0]["event"] != contract.SpanEventRetransmit {
		t.Errorf("event record = %v", recs[0])
	}
	in := recs[1]
	if in["name"] != contract.SpanClusterInvoke || in["kind"] != "internal" || in["parent"] != float64(1) ||
		in["err"] != "boom" || in[contract.TraceEndpoint] != float64(1) || in["took"] != float64(time.Millisecond) {
		t.Errorf("inner record = %v", in)
	}
	if links, _ := in["links"].([]any); len(links) != 1 {
		t.Errorf("links = %v", in["links"])
	}
	if recs[2]["name"] != contract.SpanIMInvoke || recs[2]["kind"] != "server" || recs[2]["parent"] != nil {
		t.Errorf("outer record = %v", recs[2])
	}
}

// TestNotRecordingBelowLevel: a logger not enabled for the level records
// nothing, and the span says so.
func TestNotRecordingBelowLevel(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	tr := logtrace.New(slog.New(slog.NewTextHandler(&buf, nil)), logtrace.Options{Level: slog.LevelDebug})
	_, sp := tr.StartSpan(context.Background(), contract.SpanCASE, contract.SpanStart{})
	if sp.Recording() {
		t.Error("span records below the logger's level")
	}
	sp.SetAttributes(slog.Bool(contract.TraceResumed, true))
	sp.AddEvent(contract.SpanEventSigma1)
	sp.End()
	if buf.Len() != 0 {
		t.Errorf("wrote %q", buf.String())
	}
	if _, ok := logtrace.SpanID(context.Background()); ok {
		t.Error("SpanID on Background")
	}
	//nolint:staticcheck // SA1012: nil is the case under test
	if _, ok := logtrace.SpanID(nil); ok {
		t.Error("SpanID on nil")
	}
	if logtrace.New(nil, logtrace.Options{}) == nil {
		t.Error("New(nil) returned nil")
	}
}
