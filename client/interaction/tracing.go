// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"errors"
	"log/slog"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/internal/tracing"
)

// The tracer ports of client/exchange (internal/exchangeseam, form V),
// asserted once here: the interactions trace on the tracer of the manager
// their exchanges run on, the stack's one wiring point (concept v16 §D).
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var (
	managerTracer  = exchangeseam.ManagerTracer.(func(*exchange.Manager) tracing.Port)
	exchangeTracer = exchangeseam.ExchangeTracer.(func(*exchange.Exchange) tracing.Port)
)

// trace is the tracer port of the provider's manager.
func (c *Interaction) trace() tracing.Port { return managerTracer(c.provider.Manager()) }

// traceExchange sets the attributes of the exchange x a span's request
// runs on: the session, the exchange and, once known, the peer's fabric
// and node — the attributes that join a controller's span to the
// device's (concept v16 T7).
func traceExchange(sp tracing.Span, x *exchange.Exchange) {
	if !sp.Recording() || x == nil {
		return
	}
	s := x.Session()
	sp.SetAttributes(
		slog.Int(contract.TraceSessionID, int(s.ID())),
		slog.Int(contract.TraceExchangeID, int(x.ID())),
	)
	if fi := s.FabricIndex(); fi != 0 {
		sp.SetAttributes(slog.Int(contract.TraceFabricIndex, int(fi)))
	}
	if n := s.PeerNodeID(); n != 0 {
		sp.SetAttributes(slog.Uint64(contract.TraceNodeID, uint64(n)))
	}
}

// traceAttributePath sets the endpoint, cluster and attribute a request
// of exactly one path names, each when the path is not a wildcard there.
func traceAttributePath(sp tracing.Span, p im.ConcreteAttributePath) {
	if p.HasEndpoint {
		sp.SetAttributes(slog.Int(contract.TraceEndpoint, int(p.Endpoint)))
	}
	if p.HasCluster {
		sp.SetAttributes(slog.Uint64(contract.TraceCluster, uint64(p.Cluster)))
	}
	if p.HasAttribute {
		sp.SetAttributes(slog.Uint64(contract.TraceAttribute, uint64(p.Attribute)))
	}
}

// traceCommandPath sets the endpoint, cluster and command of an invoke of
// exactly one command.
func traceCommandPath(sp tracing.Span, p im.ConcreteCommandPath) {
	sp.SetAttributes(
		slog.Int(contract.TraceEndpoint, int(p.Endpoint)),
		slog.Uint64(contract.TraceCluster, uint64(p.Cluster)),
		slog.Uint64(contract.TraceCommand, uint64(p.Command)),
	)
}

// traceReport sets the counts of a report read in chunks chunks.
func traceReport(sp tracing.Span, r *Report, chunks int) {
	if !sp.Recording() || r == nil {
		return
	}
	sp.SetAttributes(
		slog.Int(contract.TraceAttributeReports, len(r.Attributes)+len(r.Statuses)),
		slog.Int(contract.TraceEventReports, len(r.Events)+len(r.EventStatuses)),
		slog.Int(contract.TraceChunks, chunks),
	)
}

// endClient ends a client span: every error the caller gets fails it,
// and a status the peer answered with is its matter.status (concept v16
// §E, the client rule).
func endClient(sp tracing.Span, err error) {
	if err != nil {
		if se := (*StatusError)(nil); sp.Recording() && errors.As(err, &se) {
			sp.SetAttributes(slog.String(contract.TraceStatus, se.Status.String()))
		}
		sp.Fail(err)
	}
	sp.End()
}

// failsServer reports whether status is one by which a node could not
// serve — Failure, Busy, ResourceExhausted — and so fails a server span;
// any other is meant for the requester and is only its matter.status
// (concept v16 §E, the server rule).
func failsServer(status contract.Status) bool {
	return status == contract.StatusFailure || status == contract.StatusBusy || status == contract.StatusResourceExhausted
}
