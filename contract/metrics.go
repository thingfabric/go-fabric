// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import (
	"context"
	"log/slog"
)

// Metrics is the port a host implements to receive the module's
// operational counters and gauges: a Prometheus or OpenTelemetry adapter,
// the stdlib expvar one the module ships
// (thingfabric.dev/go-fabric/node/metrics/expvar), or a test's fake.
// The module never imports a metrics library (ADR 0025 principle 12).
//
// The names are the Metric… constants of this package; each states what
// one unit is. A name carries attributes (labels) only from a bounded
// set — the fabric index and the session type, the [TraceFabricIndex]
// and [TraceSessionType] keys of the spans and the logs, with the same
// value kinds — and each name a fixed set of them, in a fixed order
// ([MetricAttributeKeys]): every call of a name carries exactly that set.
// A key whose values are unbounded (a node id, a session, an exchange, a
// subscription, a path) is never a metric attribute; a span answers that
// split (docs/guides/observability.md).
//
// A gauge with attributes is one level per attribute set: the module sets
// each set's level (no unlabelled total beside them), and a set it once
// reported is set to 0 when it empties. An implementation that keeps no
// labels sums a counter over the sets and keeps a gauge's levels per set
// to sum them; ignoring the attributes of a counter is valid.
//
// An implementation must not retain or modify attrs beyond the call: the
// module passes shared, precomputed slices on its hot paths.
//
// Calls arrive on the goroutine that observed the event — the receive
// path, a timer, the MRP pump — so an implementation must be safe for
// concurrent use and must not block: a slow Counter delays the datagram
// that triggered it. A nil Metrics records nothing at the cost of a nil
// check.
//
// ctx is the context of the work that observed the event: a controller
// request's for what a request counts, without its cancellation and
// deadline ([context.WithoutCancel]), and otherwise the run's (the
// session table, a subscription's run, the MRP pump) — the values a
// host's HandlerContext hook put on it, which an exemplar or a trace link
// reads. An implementation reads values from it and never waits on it.
type Metrics interface {
	// Counter adds delta (at least one) to the monotonic counter name,
	// of the attribute set attrs ([MetricAttributeKeys]).
	Counter(ctx context.Context, name string, delta int64, attrs ...slog.Attr)
	// Gauge sets the gauge name of the attribute set attrs to value, the
	// current level.
	Gauge(ctx context.Context, name string, value int64, attrs ...slog.Attr)
}

// The named metric set. The names are spec-near — the Matter terms for
// what is counted — not the names of matter.js internals, so a dashboard
// survives a refactor of the code that feeds it.
const (
	// MetricSessionsOpen is a gauge: the secure sessions (PASE and CASE)
	// with key material, per fabric index and session type, set whenever a
	// session is established, adopted onto a fabric or closed. An id a
	// handshake only reserved is no session and is not counted.
	MetricSessionsOpen = "sessions.open"
	// MetricSubscriptionsActive is a gauge: the subscriptions the node
	// serves, per fabric index, set whenever one is established, restored
	// or closed.
	MetricSubscriptionsActive = "subscriptions.active"
	// MetricIMReceived is a counter: one Interaction Model message
	// received — the count GeneralDiagnostics DeviceLoadStatus reports as
	// TotalInteractionModelMessagesReceived, here per fabric index and
	// session type of the session it arrived on.
	MetricIMReceived = "im.received"
	// MetricIMSent is a counter: one Interaction Model message sent — the
	// count DeviceLoadStatus reports as TotalInteractionModelMessagesSent,
	// here per fabric index and session type of the session it left on.
	MetricIMSent = "im.sent"
	// MetricPASEFailures is a counter: one PASE pairing attempt that
	// failed (a wrong passcode, a broken handshake), not a retransmitted
	// step.
	MetricPASEFailures = "pase.failures"
	// MetricPASELockouts is a counter: one PASE lockout engaged after the
	// failure cap was reached; the commissioning window closes with it.
	MetricPASELockouts = "pase.lockouts"
	// MetricAggregatorReassemblies is a counter: one completed
	// reassembly of the bridged-device topology under the Aggregator.
	MetricAggregatorReassemblies = "aggregator.reassemblies"
	// MetricMRPRetransmits is a counter: one reliable message sent again
	// because its acknowledgement did not arrive in time (Matter §4.12),
	// per session type ("unsecured" for a handshake message).
	MetricMRPRetransmits = "mrp.retransmits"
	// MetricPanicsRecovered is a counter: one panic recovered in a
	// cluster server, whose command, write or read is answered FAILURE,
	// on the datagram or connection path, or on a goroutine of the bridge
	// that runs host code; there the message or the step was dropped.
	MetricPanicsRecovered = "panics.recovered"
	// MetricPairFailures is a counter: one failed pairing of a controller
	// — a Pair that returned an error; a step that failed inside a pairing
	// that went on (one discovery transport of a race) is not counted.
	MetricPairFailures = "pair.failures"
	// MetricCASEUnresponsive is a counter: one CASE establishment of a
	// controller that retransmitted past its MRP budget unanswered, once
	// per exhausted budget.
	MetricCASEUnresponsive = "case.unresponsive"
	// MetricReachabilityProbes is a counter: one reachability probe run of
	// a controller that probed a peer, whatever its verdict.
	MetricReachabilityProbes = "reachability.probes"
	// MetricICDCheckInsMissed is a counter: one ICD Check-In a controller
	// expected from a registered LIT peer and did not receive.
	MetricICDCheckInsMissed = "icd.checkins_missed"
)

// MetricNames are the names of the named set, in the order the guide's
// table lists them.
func MetricNames() []string {
	return []string{
		MetricSessionsOpen, MetricSubscriptionsActive, MetricIMReceived, MetricIMSent,
		MetricPASEFailures, MetricPASELockouts, MetricAggregatorReassemblies,
		MetricMRPRetransmits, MetricPanicsRecovered,
		MetricPairFailures, MetricCASEUnresponsive, MetricReachabilityProbes, MetricICDCheckInsMissed,
	}
}

// The values of [TraceSessionType] on a metric. A span names only the
// first three; a metric's set is complete, so it names the session a
// handshake runs on and a session it cannot describe as well.
const (
	// MetricSessionPASE is a PASE (commissioning) session.
	MetricSessionPASE = "pase"
	// MetricSessionCASE is a CASE (operational) session.
	MetricSessionCASE = "case"
	// MetricSessionGroup is a group session.
	MetricSessionGroup = "group"
	// MetricSessionUnsecured is the unsecured session (id 0) a PASE or
	// CASE handshake runs on.
	MetricSessionUnsecured = "unsecured"
	// MetricSessionUnknown is a secure session the node no longer
	// describes when it counts: one closed between the message and the
	// count.
	MetricSessionUnknown = "unknown"
)

// MetricAttributeKeys returns the attribute keys every call of the metric
// name carries, in the order it carries them; nil for a name without
// attributes and for a name outside the set. The keys are bounded:
//
//   - [TraceFabricIndex] (slog.Int) is the fabric's index on this node,
//     1 to 254; 0 (datatype.NoFabric, connectedhomeip's
//     kUndefinedFabricIndex) where the session has none — the unsecured
//     session, a PASE session before AddNOC — or the node resolves none
//     for it (a group message on the unicast path, a session closed
//     before the count).
//   - [TraceSessionType] (slog.String) is one of the MetricSession…
//     values.
//
// A host's adapter may key its series on them as they are: the set of
// values is at most 255 fabric indexes times five types.
func MetricAttributeKeys(name string) []string {
	switch name {
	case MetricSessionsOpen, MetricIMReceived, MetricIMSent:
		return []string{TraceFabricIndex, TraceSessionType}
	case MetricSubscriptionsActive:
		return []string{TraceFabricIndex}
	case MetricMRPRetransmits:
		return []string{TraceSessionType}
	default:
		return nil
	}
}
