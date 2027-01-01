// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// HealthSample is one verdict of the node's health probe
// ([bridge.HealthSample]): Healthy while the operational UDP socket is
// bound and receives and the DNS-SD advertiser answers, with an English Note
// that names what is wrong.
type HealthSample = bridge.HealthSample

// DefaultProbeInterval is the probe cadence a zero [Health].Interval
// selects ([bridge.DefaultProbeInterval], 30 s).
const DefaultProbeInterval = bridge.DefaultProbeInterval

// Health configures the node's health probe (bridge.StartHealthProbe):
// from [Node.Start] to [Node.Stop] the node checks on [Config].Clock
// whether controllers can reach it ([bridge.Bridge.NetworkErr]) and hands each verdict to the callbacks
// [Node.OnHealthSample] registered; [Node.Health] returns the last one.
// A non-nil [Config].Health runs the probe, an optional sub-system (ADR
// 0025 principle 2).
type Health struct {
	// Interval is the probe cadence; 0 is [DefaultProbeInterval].
	Interval time.Duration
}

// healthProbe is the node's probe: the last sample and the host's
// callbacks, behind the bridge's HealthRecorder.
type healthProbe struct {
	onSample func(context.Context, HealthSample)
	stop     func()

	// mu guards last and seen.
	mu   sync.Mutex
	last HealthSample
	seen bool
}

// Record implements bridge.HealthRecorder.
func (p *healthProbe) Record(ctx context.Context, _ string, s HealthSample) { p.record(ctx, s) }

// RecordUnhealthy implements bridge.HealthRecorder.
func (p *healthProbe) RecordUnhealthy(ctx context.Context, _ string, s HealthSample) {
	p.record(ctx, s)
}

func (p *healthProbe) record(ctx context.Context, s HealthSample) {
	p.mu.Lock()
	p.last, p.seen = s, true
	p.mu.Unlock()
	if p.onSample != nil {
		p.onSample(ctx, s)
	}
}

// healthEvent is one verdict with the context it is delivered under.
type healthEvent struct {
	ctx context.Context //nolint:containedctx // the verdict's delivery context, handed to the listener
	s   HealthSample
}

// startHealthProbe begins the probe Config.Health asks for; Start calls
// it once the bridge's listener is bound.
func (n *Node) startHealthProbe() {
	h := n.cfg.Health
	if h == nil {
		return
	}
	p := &healthProbe{onSample: func(ctx context.Context, s HealthSample) {
		n.healthListeners.Emit(n.logger, observerPanic, "health_sample", healthEvent{ctx, s})
	}}
	p.stop = bridge.StartHealthProbeWithClock(n.life, n.cfg.Clock, n.br, p, h.Interval)
	n.healthMu.Lock()
	n.health = p
	n.healthMu.Unlock()
}

// stopHealthProbe ends the probe before the bridge stops, so the
// listener's teardown is not reported as a failure; [Node.Health] keeps
// the last verdict.
func (n *Node) stopHealthProbe() {
	n.healthMu.Lock()
	p := n.health
	n.healthMu.Unlock()
	if p != nil {
		p.stop()
	}
}

// OnHealthSample registers fn for every verdict of the health probe
// ([Config].Health), the first at [Node.Start]. An unhealthy one (Healthy
// false) is a condition the probe states, not a sample — what
// bridge.HealthRecorder.RecordUnhealthy receives — so a host that damps
// flapping samples records it at once. fn runs inline on the probe's
// goroutine and must not block; [Node.OnHealthSampleAsync] queues it
// instead. fn takes the probe's context, the node's lifetime values
// without its cancellation. It returns the unsubscribe function (ADR 0025
// principle 8).
func (n *Node) OnHealthSample(fn func(ctx context.Context, s HealthSample)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	return n.healthListeners.Add(func(e healthEvent) { fn(e.ctx, e.s) })
}

// OnHealthSampleAsync is [Node.OnHealthSample] with fn queued on the
// node's callback goroutine, one call after the other, while the node
// runs; Stop waits for every queued call until its context ends. fn takes the probe's
// context, entered (internal/hostcall.Enter).
func (n *Node) OnHealthSampleAsync(fn func(ctx context.Context, s HealthSample)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	return n.healthListeners.Add(func(e healthEvent) {
		ctx := hostcall.Enter(e.ctx)
		n.queued(ctx, "health_sample", func(ctx context.Context) { fn(ctx, e.s) })
	})
}

// Health returns the health probe's last verdict; false before the first
// one and when [Config].Health runs no probe.
func (n *Node) Health() (HealthSample, bool) {
	n.healthMu.Lock()
	p := n.health
	n.healthMu.Unlock()
	if p == nil {
		return HealthSample{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last, p.seen
}
