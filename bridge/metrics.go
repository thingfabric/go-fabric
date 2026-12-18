// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im/subscription"
)

// metricsPort holds the attached [contract.Metrics]; the bridge keeps it
// behind an atomic pointer because the record sites sit on the receive
// path, which runs concurrently with an attach.
type metricsPort struct{ m contract.Metrics }

// AttachMetrics wires the port the bridge reports its named counters and
// gauges to ([contract.MetricNames]): Interaction Model messages,
// sessions, subscriptions, PASE failures and lockouts, MRP retransmits
// and recovered panics. Passing nil detaches it; without one nothing is
// recorded. The counters the bridge keeps for its own readers
// ([Bridge.DeviceLoad], the PASE lockout, the listeners' RecoveredPanics)
// count on regardless.
//
// Safe to call while the bridge serves. The panic hook reaches a listener
// opened after the attach; the node attaches before Start.
func (b *Bridge) AttachMetrics(m contract.Metrics) {
	if b == nil {
		return
	}
	if m == nil {
		b.obs.metrics.Store(nil)
		return
	}
	b.obs.metrics.Store(&metricsPort{m: m})
}

// count adds one to the counter name when a port is attached. ctx is the
// context of the work that observed the event — a request's where one is
// counted, the run's values ([Bridge.runValues]) otherwise; the port gets
// it without its cancellation ([contract.Metrics]).
func (b *Bridge) count(ctx context.Context, name string) {
	if p := b.obs.metrics.Load(); p != nil {
		p.m.Counter(context.WithoutCancel(ctx), name, 1)
	}
}

// gauge sets the gauge name when a port is attached; ctx as for
// [Bridge.count].
func (b *Bridge) gauge(ctx context.Context, name string, value int64) {
	if p := b.obs.metrics.Load(); p != nil {
		p.m.Gauge(context.WithoutCancel(ctx), name, value)
	}
}

// countRun adds one to the counter name under the run's values
// ([Bridge.runValues]): for a count on a path that holds no request's
// context — a send, a retransmission, a recovered panic.
//
//nolint:contextcheck // the run's values by design: the path counted has no request context to pass
func (b *Bridge) countRun(name string) { b.count(b.runValues(), name) }

// panicRecovered is the listeners' panic hook: one recovered panic,
// counted under the run's values — the handler that panicked has no
// context the hook could reach.
func (b *Bridge) panicRecovered() { b.countRun(contract.MetricPanicsRecovered) }

// SessionCounter is the optional capability of a [SessionRegistry] to
// count its sessions (secure/operational.Manager.Active): the
// sessions.open gauge of the metrics port reads it; a registry without
// it leaves the gauge unset.
type SessionCounter interface{ Active() int }

// sessionCounterRef holds the attached registry's counter, nil when the
// registry does not count; atomic so the close hook, which may run under
// the bridge's lock, never takes it.
type sessionCounterRef struct{ c SessionCounter }

// recordSessionsOpen sets the sessions.open gauge from the session
// registry, when a port is attached and the registry counts. ctx as for
// [Bridge.count].
func (b *Bridge) recordSessionsOpen(ctx context.Context) {
	if b.obs.metrics.Load() == nil {
		return
	}
	if ref := b.obs.sessionCount.Load(); ref != nil {
		b.gauge(ctx, contract.MetricSessionsOpen, int64(ref.c.Active()))
	}
}

// recordSubscriptionsActive sets the subscriptions.active gauge from m,
// when a port is attached. The callers hold m: the close hook runs where
// the bridge's lock may be held. ctx as for [Bridge.count].
func (b *Bridge) recordSubscriptionsActive(ctx context.Context, m *subscription.Manager) {
	if m == nil || b.obs.metrics.Load() == nil {
		return
	}
	b.gauge(ctx, contract.MetricSubscriptionsActive, int64(m.Active()))
}
