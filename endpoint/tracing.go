// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"errors"
	"log/slog"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/tracing"
)

// SetTracer wires the port the dispatcher reports its cluster calls to
// ([contract.Tracer], concept v16 §E): one span around each cluster
// server's handler of an invoked command ([contract.SpanClusterInvoke])
// and each written attribute ([contract.SpanClusterWrite]). The span is
// the child of the span the request's context carries, and the server
// runs under the context carrying it, so a host callback the server
// reaches — an OnChanged observer, a command handler — sees it as its
// parent. Passing nil detaches it; without one nothing is traced, at the
// cost of a nil check.
//
// Tracing is observation only: the dispatcher answers the same statuses
// with a tracer and without. The bridge sets its own tracer on every
// dispatcher it assembles (Bridge.AttachTracer). Safe while requests are
// being dispatched; a request view ([TopologyDispatcher.ForRequest])
// reads its dispatcher's.
func (d *TopologyDispatcher) SetTracer(t contract.Tracer) {
	if d == nil {
		return
	}
	if d.base != nil {
		d.base.SetTracer(t)
		return
	}
	if t == nil {
		d.tracer.Store(nil)
		return
	}
	p := tracing.New(t)
	d.tracer.Store(&p)
}

// trace is the wired tracing port, the zero port when none is.
func (d *TopologyDispatcher) trace() tracing.Port {
	if d == nil {
		return tracing.Port{}
	}
	if d.base != nil {
		return d.base.trace()
	}
	if p := d.tracer.Load(); p != nil {
		return *p
	}
	return tracing.Port{}
}

// errClusterPanic fails a cluster span whose server panicked; the panic
// goes on unchanged.
var errClusterPanic = errors.New("endpoint: cluster server panicked")

// matterInvokeTraced is srv.MatterInvoke under a [contract.SpanClusterInvoke]
// span when tr has a tracer, srv.MatterInvoke itself when not.
func matterInvokeTraced(ctx context.Context, tr tracing.Port, srv contract.ClusterServer, at datatype.EndpointNumber, cluster datatype.ClusterID, cmdID datatype.CommandID, fields any) (resp any, err error) {
	if !tr.Enabled() {
		return srv.MatterInvoke(ctx, cmdID, fields)
	}
	sctx, sp := tr.Start(ctx, contract.SpanClusterInvoke, contract.SpanInternal)
	ended := false
	defer func() {
		if !ended { // the server panicked: the span ends, the panic goes on
			sp.Fail(errClusterPanic)
			sp.End()
		}
	}()
	resp, err = srv.MatterInvoke(sctx, cmdID, fields)
	ended = true
	status := clusterSpanStatus(err)
	if sp.Recording() {
		sp.SetAttributes(
			slog.Int(contract.TraceEndpoint, int(at)),
			slog.Uint64(contract.TraceCluster, uint64(cluster)),
			slog.Uint64(contract.TraceCommand, uint64(cmdID)),
			slog.String(contract.TraceStatus, status.String()))
	}
	if status == contract.StatusFailure {
		sp.Fail(err)
	}
	sp.End()
	return resp, err
}

// matterWriteTraced is srv.MatterWrite under a [contract.SpanClusterWrite]
// span when tr has a tracer, srv.MatterWrite itself when not.
func matterWriteTraced(ctx context.Context, tr tracing.Port, srv contract.ClusterServer, at datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID, v any) (changed []datatype.AttributeID, err error) {
	if !tr.Enabled() {
		return srv.MatterWrite(ctx, attr, v)
	}
	sctx, sp := tr.Start(ctx, contract.SpanClusterWrite, contract.SpanInternal)
	ended := false
	defer func() {
		if !ended {
			sp.Fail(errClusterPanic)
			sp.End()
		}
	}()
	changed, err = srv.MatterWrite(sctx, attr, v)
	ended = true
	status := clusterSpanStatus(err)
	if sp.Recording() {
		sp.SetAttributes(
			slog.Int(contract.TraceEndpoint, int(at)),
			slog.Uint64(contract.TraceCluster, uint64(cluster)),
			slog.Uint64(contract.TraceAttribute, uint64(attr)),
			slog.String(contract.TraceStatus, status.String()))
	}
	if status == contract.StatusFailure {
		sp.Fail(err)
	}
	sp.End()
	return changed, err
}

// clusterSpanStatus is the status a cluster call's error answers
// ([classifyError]): Success without one. A cluster span fails only on
// FAILURE — a handler error that names no status of its own, or names
// FAILURE (concept v16 §E); a status the handler names for the requester
// (ConstraintError, InvalidCommand …) is the span's matter.status alone.
func clusterSpanStatus(err error) contract.Status {
	status, _, _ := classifyError(err)
	return status
}
