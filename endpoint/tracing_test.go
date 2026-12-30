// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// clusterCallServer answers every write and invoke with err, or panics.
type clusterCallServer struct {
	err    error
	panics bool
	seen   int
}

func (s *clusterCallServer) MatterWrite(ctx context.Context, attr datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	s.seen, _ = tracetest.SpanFromContext(ctx)
	if s.panics {
		panic("cluster server")
	}
	return nil, s.err
}

func (s *clusterCallServer) MatterInvoke(ctx context.Context, _ datatype.CommandID, _ any) (any, error) {
	s.seen, _ = tracetest.SpanFromContext(ctx)
	if s.panics {
		panic("cluster server")
	}
	return nil, s.err
}

func (s *clusterCallServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	return nil, false
}

func (s *clusterCallServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: 0x0006}
}

// TestClusterSpans: a cluster call is an internal span the server runs
// under, with the path and the status; it fails on FAILURE — an error
// naming no status of its own — and not on a status the handler names for
// the requester; a panic ends it failed and goes on.
func TestClusterSpans(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		err    error
		panics bool
		status string
		failed bool
	}{
		{name: "success", status: "Success"},
		{name: "plain error", err: errors.New("broken"), status: "Failure", failed: true},
		{name: "requester status", err: contract.StatusError{Status: contract.StatusConstraintError}, status: "ConstraintError"},
		{name: "panic", panics: true, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := tracetest.New(t)
			tr := tracing.New(rec)
			srv := &clusterCallServer{err: tc.err, panics: tc.panics}
			call := func(f func()) {
				defer func() {
					if r := recover(); (r != nil) != tc.panics {
						t.Errorf("recovered %v, want a panic %v", r, tc.panics)
					}
				}()
				f()
			}
			call(func() { _, _ = matterInvokeTraced(context.Background(), tr, srv, 1, 0x0006, 0x02, nil) })
			invokeSeen := srv.seen
			call(func() { _, _ = matterWriteTraced(context.Background(), tr, srv, 1, 0x0006, 0x4001, uint16(1)) })
			rec.RequireEnded(t)
			for i, name := range []string{contract.SpanClusterInvoke, contract.SpanClusterWrite} {
				got := rec.Named(name)
				if len(got) != 1 {
					t.Fatalf("%d %s spans", len(got), name)
				}
				sp := got[0]
				if sp.Kind != contract.SpanInternal || (sp.Err != nil) != tc.failed {
					t.Errorf("%s: kind %v, err %v, want failed %v", name, sp.Kind, sp.Err, tc.failed)
				}
				seen := invokeSeen
				if i == 1 {
					seen = srv.seen
				}
				if seen != sp.ID {
					t.Errorf("%s: the server ran under span %d, want %d", name, seen, sp.ID)
				}
				if tc.panics {
					continue
				}
				if st := sp.Attrs[contract.TraceStatus].String(); st != tc.status {
					t.Errorf("%s: status %q, want %q", name, st, tc.status)
				}
				if ep := sp.Attrs[contract.TraceEndpoint].Int64(); ep != 1 {
					t.Errorf("%s: endpoint %d", name, ep)
				}
			}
		})
	}
}

// TestClusterSpansOffAllocateNothing is rule T5 for the cluster call:
// without a tracer it allocates exactly what the server's own call does.
func TestClusterSpansOffAllocateNothing(t *testing.T) {
	srv := &clusterCallServer{}
	ctx := context.Background()
	var d TopologyDispatcher
	direct := testing.AllocsPerRun(100, func() {
		_, _ = srv.MatterInvoke(ctx, 0x02, nil)
		_, _ = srv.MatterWrite(ctx, 0x4001, nil)
	})
	traced := testing.AllocsPerRun(100, func() {
		tr := d.trace()
		_, _ = matterInvokeTraced(ctx, tr, srv, 1, 0x0006, 0x02, nil)
		_, _ = matterWriteTraced(ctx, tr, srv, 1, 0x0006, 0x4001, nil)
	})
	if traced != direct {
		t.Errorf("the cluster call allocates %v times without a tracer, the server alone %v", traced, direct)
	}
}

// TestSetTracerReachesRequestViews: a request view traces with its
// dispatcher's tracer, set before or after the view was made.
func TestSetTracerReachesRequestViews(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(&Topology{Version: versiontest.Profile()})
	view := d.ForRequest()
	if view.trace().Enabled() {
		t.Fatal("a view traces before a tracer is set")
	}
	d.SetTracer(tracetest.New(t))
	if !view.trace().Enabled() || !d.ForRequest().trace().Enabled() {
		t.Error("a view does not see its dispatcher's tracer")
	}
	view.SetTracer(nil)
	if d.trace().Enabled() {
		t.Error("detaching through a view left the dispatcher traced")
	}
	var nilD *TopologyDispatcher
	nilD.SetTracer(nil)
	if nilD.trace().Enabled() {
		t.Error("a nil dispatcher traces")
	}
}
