// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/metriclabel"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/secure/operational"
)

// AttachMetrics wires the port the bridge reports its named counters and
// gauges to ([contract.MetricNames]): Interaction Model messages,
// sessions, subscriptions, PASE failures and lockouts, MRP retransmits
// and recovered panics. Passing nil detaches it; without one nothing is
// recorded. The counters the bridge keeps for its own readers
// ([Bridge.DeviceLoad], the PASE lockout, the listeners' RecoveredPanics)
// count on regardless.
//
// Safe to call while the bridge serves. The panic hook reaches a listener
// opened after the attach; the node attaches before Start. A port
// detached or swapped while the bridge serves is left with every
// attribute set of the two gauges at 0, and a port swapped in gets the
// current levels at once; a record already under way at the swap may
// still reach the port it loaded.
func (b *Bridge) AttachMetrics(m contract.Metrics) {
	if b == nil {
		return
	}
	next := metriclabel.PortOf(m)
	if prev := b.obs.metrics.Swap(next); prev == nil {
		return
	}
	ctx := b.runValues()
	b.zeroGauges(ctx)
	if next != nil {
		b.recordSessionsOpen(ctx)
		b.recordSubscriptionsActive(ctx, b.subscriptionManagerLocked())
	}
}

// count adds one to the counter name of the attribute set attrs
// ([contract.MetricAttributeKeys]) when a port is attached. ctx is the
// context of the work that observed the event — a request's where one is
// counted, the run's values ([Bridge.runValues]) otherwise; the port gets
// it without its cancellation ([contract.Metrics]).
func (b *Bridge) count(ctx context.Context, name string, attrs ...slog.Attr) {
	if p := b.obs.metrics.Load(); p != nil {
		p.M.Counter(context.WithoutCancel(ctx), name, 1, attrs...)
	}
}

// metricsAttached reports whether a port is attached: a record site
// whose attribute set costs a lookup resolves it only then.
func (b *Bridge) metricsAttached() bool { return b.obs.metrics.Load() != nil }

// metricsPortOf is the attached port, nil for none.
func (b *Bridge) metricsPortOf() *metriclabel.Port { return b.obs.metrics.Load() }

// countRun adds one to the counter name under the run's values
// ([Bridge.runValues]): for a count on a path that holds no request's
// context — a send, a retransmission, a recovered panic.
//
//nolint:contextcheck // the run's values by design: the path counted has no request context to pass
func (b *Bridge) countRun(name string, attrs ...slog.Attr) { b.count(b.runValues(), name, attrs...) }

// panicRecovered is the listeners' panic hook: one recovered panic,
// counted under the run's values — the handler that panicked has no
// context the hook could reach.
func (b *Bridge) panicRecovered() { b.countRun(contract.MetricPanicsRecovered) }

// contain runs fn, host code or the handling of a peer's message on a
// goroutine of the bridge's own, and keeps a panic of it from ending the
// process: logged with its stack under event and counted as the
// listeners' ([observe.Contain]).
func (b *Bridge) contain(event string, fn func()) {
	if observe.Contain(b.logger, "matter.bridge.panic", event, fn) {
		b.panicRecovered()
	}
}

// runAfterResponse runs the work the commands of an interaction left for after its
// response. The response is out by then, so a panic of one is not the answer's: it ends
// here, and the others still run.
func (b *Bridge) runAfterResponse(after *im.AfterResponse) {
	after.RunEach(func(fn func()) { b.contain("after_response", fn) })
}

// sessionMetricAttrs is the attribute set (fabric index, session type)
// of a message on sessionID with the header's session type: the
// unsecured session (id 0) has no fabric; a group message's fabric is not
// resolved on this path (fabric 0); a secure session's comes from its
// descriptor, and one the lookup no longer describes is "unknown" on no
// fabric ([contract.MetricAttributeKeys]).
func (b *Bridge) sessionMetricAttrs(sessionID datatype.SessionID, group bool) []slog.Attr {
	switch {
	case group:
		return metriclabel.FabricSession(datatype.NoFabric, metriclabel.Group)
	case sessionID == 0:
		return metriclabel.FabricSession(datatype.NoFabric, metriclabel.Unsecured)
	}
	d, ok := b.describeSession(sessionID)
	if !ok {
		return metriclabel.FabricSession(datatype.NoFabric, metriclabel.Unknown)
	}
	t := metriclabel.OfAuthMode(d.AuthMode)
	if t != metriclabel.PASE && t != metriclabel.CASE {
		return metriclabel.FabricSession(datatype.NoFabric, metriclabel.Unknown)
	}
	fabric := d.Fabric
	if fabric == endpointpkg.FabricIndexUnresolvable {
		fabric = datatype.NoFabric
	}
	return metriclabel.FabricSession(fabric, t)
}

// countIM counts one Interaction Model message of name (im.received or
// im.sent) on sessionID, with its attribute set
// ([Bridge.sessionMetricAttrs]); group says the header names a group
// session. ctx as for [Bridge.count].
func (b *Bridge) countIM(ctx context.Context, name string, sessionID datatype.SessionID, group bool) {
	if !b.metricsAttached() {
		return
	}
	b.count(ctx, name, b.sessionMetricAttrs(sessionID, group)...)
}

// countIMRun is [Bridge.countIM] under the run's values, for a send that
// holds no request's context.
//
//nolint:contextcheck // the run's values by design, as countRun
func (b *Bridge) countIMRun(name string, sessionID datatype.SessionID, group bool) {
	if !b.metricsAttached() {
		return
	}
	b.countIM(b.runValues(), name, sessionID, group)
}

// countRetransmit counts one MRP retransmission on sessionID, of its
// session type ([contract.MetricMRPRetransmits]).
func (b *Bridge) countRetransmit(sessionID datatype.SessionID) {
	if !b.metricsAttached() {
		return
	}
	t := metriclabel.Unsecured
	if sessionID != 0 {
		t = metriclabel.Unknown
		if d, ok := b.describeSession(sessionID); ok {
			if mt := metriclabel.OfAuthMode(d.AuthMode); mt == metriclabel.PASE || mt == metriclabel.CASE {
				t = mt
			}
		}
	}
	b.countRun(contract.MetricMRPRetransmits, metriclabel.Session(t)...)
}

// SessionCounter is the optional capability of a [SessionRegistry] to
// count its live sessions by PASE mark and fabric
// (secure/operational.Manager.SessionCounts): the sessions.open gauge of
// the metrics port reads it; a registry without it leaves the gauge
// unset.
type SessionCounter interface {
	SessionCounts() []operational.SessionCount
}

// sessionCounterRef holds the attached registry's counter, nil when the
// registry does not count; atomic so the close hook, which may run under
// the bridge's lock, never takes it.
type sessionCounterRef struct{ c SessionCounter }

// recordSessionsOpen sets the sessions.open gauge from the session
// registry, one level per (fabric index, session type), when a port is
// attached and the registry counts; a set that emptied since it was last
// reported is set to 0. ctx as for [Bridge.count].
func (b *Bridge) recordSessionsOpen(ctx context.Context) {
	m := b.metricsPortOf()
	ref := b.obs.sessionCount.Load()
	if m == nil || ref == nil {
		return
	}
	b.obs.sessionsOpen.Set(context.WithoutCancel(ctx), m, contract.MetricSessionsOpen, func() []metriclabel.Level {
		counts := ref.c.SessionCounts()
		levels := make([]metriclabel.Level, 0, len(counts))
		for _, c := range counts {
			t := metriclabel.CASE
			if c.PASE {
				t = metriclabel.PASE
			}
			levels = append(levels, metriclabel.Level{Attrs: metriclabel.FabricSession(c.FabricIndex, t), Value: int64(c.Sessions)})
		}
		return levels
	})
}

// recordSubscriptionsActive sets the subscriptions.active gauge from m,
// one level per fabric index, when a port is attached; a fabric whose
// last subscription closed is set to 0. The callers hold m: the close
// hook runs where the bridge's lock may be held. ctx as for
// [Bridge.count].
func (b *Bridge) recordSubscriptionsActive(ctx context.Context, m *subscription.Manager) {
	port := b.metricsPortOf()
	if m == nil || port == nil {
		return
	}
	b.obs.subscriptionsActive.Set(context.WithoutCancel(ctx), port, contract.MetricSubscriptionsActive, func() []metriclabel.Level {
		byFabric := m.CountByFabric()
		levels := make([]metriclabel.Level, 0, len(byFabric))
		for f, n := range byFabric {
			levels = append(levels, metriclabel.Level{Attrs: metriclabel.Fabric(f), Value: int64(n)})
		}
		slices.SortFunc(levels, func(x, y metriclabel.Level) int {
			return int(x.Attrs[0].Value.Int64() - y.Attrs[0].Value.Int64())
		})
		return levels
	})
}

// zeroGauges sets every attribute set the labelled gauges reported to 0,
// on the port that received it: the node's sessions and subscriptions are
// gone once it stopped, and a port detached or swapped keeps no level.
func (b *Bridge) zeroGauges(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	b.obs.sessionsOpen.Zero(ctx, contract.MetricSessionsOpen)
	b.obs.subscriptionsActive.Zero(ctx, contract.MetricSubscriptionsActive)
}
