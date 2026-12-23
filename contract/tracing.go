// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import (
	"context"
	"log/slog"
)

// Tracer is the port a host implements to receive the module's spans: an
// OpenTelemetry adapter of the host's own (docs/guides/observability.md
// §Tracing has one), the stdlib reference adapter the module ships
// (thingfabric.dev/go-fabric/node/tracing/logtrace), or a test's
// recorder. The module never imports a tracing library.
//
// A span covers one unit of Matter work with a beginning and an end: an
// Interaction Model request served or sent, the cluster call under an
// invoke or a write, a PASE or CASE handshake, a commissioning and each
// of its steps, a reliable send of the client stack. The names are the
// Span… constants ([SpanNames]); the attribute keys the Trace…
// constants ([TraceAttrKeys]); the event names the SpanEvent… constants
// ([SpanEventNames]). Nothing else is ever passed: no secret, no
// attribute value or command field, no network address.
//
// Tracing is observation only. With a Tracer and without, the module
// sends the same bytes, answers the same status codes in the same order
// and keeps the same state; nothing a Tracer returns is evaluated except
// the context of StartSpan and [Span.Recording].
//
// The span is the host's value. StartSpan returns a context that carries
// it under the adapter's own key; the module continues under that
// context, so every host callback of the work — an OnChanged observer, a
// command handler, a sink, a log record the host's slog handler reads —
// sees the span as its parent, with no module key involved. Of that
// context only the values count: its cancellation and deadline are
// ignored, and a module-owned request value (the accessing subject, the
// change's origin) is always answered from the module's own context,
// never from the host's. A Tracer that returns [context.Background], a
// cancelled context or nil changes nothing.
//
// A panic in an implementation is recovered by the module and drops the
// span it concerns; an error passed to [Span.Fail] has every network
// address in its text replaced by "<addr>", and unwraps to the module's
// error.
//
// Calls arrive on the goroutine doing the work — the receive path, a
// controller request, a commissioning — so an implementation must be safe
// for concurrent use and must not block. A nil Tracer traces nothing at
// the cost of a nil check: no allocation, no context wrapper.
type Tracer interface {
	// StartSpan begins a span named name as the child of the span ctx
	// carries, if any, and returns a context carrying the new one. ctx is
	// the module's context at the place, with its cancellation; the
	// implementation reads values from it and never waits on it.
	StartSpan(ctx context.Context, name string, start SpanStart) (context.Context, Span)
}

// SpanStart is what a span is known by when it begins — what a sampler
// may decide on. The attributes follow after the start, behind
// [Span.Recording].
type SpanStart struct {
	// Kind is the span's role: [SpanInternal] (the zero value),
	// [SpanServer] for work a peer asked for, [SpanClient] for work this
	// node asks a peer for.
	Kind SpanKind
	// Links are contexts whose spans caused this one without being its
	// parent: the changes a subscription report carries. The
	// implementation reads its span from each; one without a span is
	// ignored.
	Links []context.Context
}

// SpanKind is a span's role in the exchange with a peer.
type SpanKind uint8

const (
	// SpanInternal is work inside the node: a cluster call, a
	// commissioning step.
	SpanInternal SpanKind = iota
	// SpanServer is work a peer asked for: a request served, a handshake
	// answered.
	SpanServer
	// SpanClient is work this node asks a peer for: a request sent, a
	// handshake initiated, a report pushed to a subscriber.
	SpanClient
)

// String names the kind: "internal", "server" or "client".
func (k SpanKind) String() string {
	switch k {
	case SpanServer:
		return "server"
	case SpanClient:
		return "client"
	default:
		return "internal"
	}
}

// Span is one span a [Tracer] began. The module calls End exactly once,
// possibly on another goroutine than StartSpan (a handshake spans several
// datagrams); it calls the other methods only before End, from one
// goroutine at a time.
type Span interface {
	// Recording reports whether the span records attributes and events;
	// false lets the module skip building them (a sampled-out span).
	Recording() bool
	// SetAttributes sets attributes; the keys are [TraceAttrKeys].
	SetAttributes(attrs ...slog.Attr)
	// AddEvent records a point in the span; the name is one of
	// [SpanEventNames], the keys [TraceAttrKeys].
	AddEvent(name string, attrs ...slog.Attr)
	// Fail marks the span as failed. err is the module's error value,
	// for errors.As, never nil. Which outcome fails a span is stated per
	// kind in docs/guides/observability.md §Tracing: a server span fails
	// only when the node could not serve, a client span on every error
	// the caller gets back, a handshake on every handshake not
	// established.
	Fail(err error)
	// End ends the span.
	End()
}

// The named span set. The names are spec-near — the Matter terms for the
// work — so a trace query survives a refactor of the code that feeds it.
const (
	// SpanIMRead is an Interaction Model Read: served (server) or sent
	// (client), from the request to the last report.
	SpanIMRead = "matter.im.read"
	// SpanIMWrite is an Interaction Model Write, served or sent; a group
	// write is served too.
	SpanIMWrite = "matter.im.write"
	// SpanIMInvoke is an Interaction Model Invoke, served or sent; a group
	// invoke is served too.
	SpanIMInvoke = "matter.im.invoke"
	// SpanIMSubscribe is an Interaction Model Subscribe, served or sent,
	// up to the established subscription (its priming report included).
	SpanIMSubscribe = "matter.im.subscribe"
	// SpanIMReport is one subscription report: pushed by the node
	// (client) or received by the controller (server).
	SpanIMReport = "matter.im.report"
	// SpanClusterInvoke is one command path of an invoke, around the
	// cluster server's handler.
	SpanClusterInvoke = "matter.cluster.invoke"
	// SpanClusterWrite is one attribute path of a write, around the
	// cluster server's write.
	SpanClusterWrite = "matter.cluster.write"
	// SpanPASE is a PASE handshake, answered (server) or initiated
	// (client), up to the established session or the failed attempt.
	SpanPASE = "matter.pase"
	// SpanCASE is a CASE handshake, answered or initiated, resumption
	// included.
	SpanCASE = "matter.case"
	// SpanMRPSend is one reliable message of the client stack, from the
	// first send to its acknowledgement or to giving up.
	SpanMRPSend = "matter.mrp.send"
	// SpanControllerPair is one controller Pair, from the call to its
	// return.
	SpanControllerPair = "matter.controller.pair"
	// SpanCommissioning is one commissioning of a device by the
	// commissioner.
	SpanCommissioning = "matter.commissioning"
	// SpanCommissioningStep is one step of a commissioning; its
	// [TraceName] is matter.js's step name.
	SpanCommissioningStep = "matter.commissioning.step"
)

// SpanNames are the names of the named span set.
func SpanNames() []string {
	return []string{
		SpanIMRead, SpanIMWrite, SpanIMInvoke, SpanIMSubscribe, SpanIMReport,
		SpanClusterInvoke, SpanClusterWrite,
		SpanPASE, SpanCASE, SpanMRPSend,
		SpanControllerPair, SpanCommissioning, SpanCommissioningStep,
	}
}

// The named span events.
const (
	// SpanEventPBKDFParamRequest is the PBKDFParamRequest of a PASE.
	SpanEventPBKDFParamRequest = "pbkdf_param_request"
	// SpanEventPake1 is the Pake1 of a PASE.
	SpanEventPake1 = "pake1"
	// SpanEventPake3 is the Pake3 of a PASE.
	SpanEventPake3 = "pake3"
	// SpanEventSigma1 is the Sigma1 of a CASE.
	SpanEventSigma1 = "sigma1"
	// SpanEventSigma2 is the Sigma2 (or Sigma2Resume) of a CASE.
	SpanEventSigma2 = "sigma2"
	// SpanEventSigma3 is the Sigma3 of a CASE.
	SpanEventSigma3 = "sigma3"
	// SpanEventRetransmit is one retransmission of a reliable message.
	SpanEventRetransmit = "retransmit"
)

// SpanEventNames are the names of the named event set.
func SpanEventNames() []string {
	return []string{
		SpanEventPBKDFParamRequest, SpanEventPake1, SpanEventPake3,
		SpanEventSigma1, SpanEventSigma2, SpanEventSigma3,
		SpanEventRetransmit,
	}
}

// The named attribute keys: the log's keys of the same meaning
// (docs/guides/observability.md §Attribute keys) with the prefix
// "matter.", and the same value kinds, so one query finds a session in
// the logs and in the traces.
const (
	// TraceSessionID is the secure session's local id (slog.Int).
	TraceSessionID = "matter.session_id"
	// TraceExchangeID is the exchange id (slog.Int); with
	// [TraceSessionID] it joins a controller's span to the device's, as
	// Matter carries no trace context on the wire.
	TraceExchangeID = "matter.exchange_id"
	// TraceSessionType is the session's type (slog.String): "pase",
	// "case" or "group".
	TraceSessionType = "matter.session_type"
	// TraceFabricIndex is the fabric's index on this node (slog.Int).
	TraceFabricIndex = "matter.fabric_index"
	// TraceNodeID is the peer's operational node id (slog.Uint64).
	TraceNodeID = "matter.node_id"
	// TraceStatus is the Interaction Model status of the outcome
	// (slog.String, the status name).
	TraceStatus = "matter.status"
	// TracePaths is the number of request paths (slog.Int).
	TracePaths = "matter.paths"
	// TraceEventPaths is the number of event paths of a request
	// (slog.Int).
	TraceEventPaths = "matter.event_paths"
	// TraceAttributeReports is the number of attribute reports sent or
	// received (slog.Int).
	TraceAttributeReports = "matter.attribute_reports"
	// TraceEventReports is the number of event reports sent or received
	// (slog.Int).
	TraceEventReports = "matter.event_reports"
	// TraceChunks is the number of report chunks (slog.Int).
	TraceChunks = "matter.chunks"
	// TraceFabricFiltered is the request's fabric filter (slog.Bool).
	TraceFabricFiltered = "matter.fabric_filtered"
	// TraceTimed is whether the request was timed (slog.Bool).
	TraceTimed = "matter.timed"
	// TraceSuppressResponse is the request's SuppressResponse
	// (slog.Bool).
	TraceSuppressResponse = "matter.suppress_response"
	// TraceGroupID is the group of a group request (slog.Int).
	TraceGroupID = "matter.group_id"
	// TraceSubscriptionID is the subscription id (slog.Uint64).
	TraceSubscriptionID = "matter.subscription_id"
	// TraceMinInterval is a subscription's MinIntervalFloor in seconds
	// (slog.Int).
	TraceMinInterval = "matter.min_interval"
	// TraceMaxInterval is a subscription's negotiated MaxInterval in
	// seconds (slog.Int).
	TraceMaxInterval = "matter.max_interval"
	// TraceEndpoint is an endpoint number (slog.Int).
	TraceEndpoint = "matter.endpoint"
	// TraceCluster is a cluster id (slog.Uint64).
	TraceCluster = "matter.cluster"
	// TraceCommand is a command id (slog.Uint64).
	TraceCommand = "matter.command"
	// TraceAttribute is an attribute id (slog.Uint64).
	TraceAttribute = "matter.attribute"
	// TraceResumed is whether a CASE was a resumption (slog.Bool).
	TraceResumed = "matter.resumed"
	// TraceMessageCounter is a message's counter (slog.Uint64).
	TraceMessageCounter = "matter.message_counter"
	// TraceRetransmissions is the number of retransmissions of a
	// reliable message (slog.Int).
	TraceRetransmissions = "matter.retransmissions"
	// TraceDiscovery is the transport a pairing was discovered and
	// reached over (slog.String).
	TraceDiscovery = "matter.discovery"
	// TraceStep is a commissioning step's number, "n.sub" (slog.String).
	TraceStep = "matter.step"
	// TraceName is a commissioning step's name, matter.js's
	// (slog.String).
	TraceName = "matter.name"
	// TraceResult is a commissioning step's outcome (slog.String):
	// "succeeded", "skipped" or "failed".
	TraceResult = "matter.result"
)

// TraceAttrKeys are the named attribute keys.
func TraceAttrKeys() []string {
	return []string{
		TraceSessionID, TraceExchangeID, TraceSessionType, TraceFabricIndex, TraceNodeID,
		TraceStatus, TracePaths, TraceEventPaths, TraceAttributeReports, TraceEventReports,
		TraceChunks, TraceFabricFiltered, TraceTimed, TraceSuppressResponse, TraceGroupID,
		TraceSubscriptionID, TraceMinInterval, TraceMaxInterval,
		TraceEndpoint, TraceCluster, TraceCommand, TraceAttribute,
		TraceResumed, TraceMessageCounter, TraceRetransmissions, TraceDiscovery,
		TraceStep, TraceName, TraceResult,
	}
}
