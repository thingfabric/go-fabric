// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
)

// The named metric set the controller reports to [Config].Metrics — the
// contract's names, here so a host reads them where it configures the
// port. docs/guides/observability.md tables them with their sources.
const (
	// MetricSessionsOpen is a gauge: the secure sessions of the
	// controller's peers, set whenever one is established or leaves its
	// peer.
	MetricSessionsOpen = contract.MetricSessionsOpen
	// MetricMRPRetransmits is a counter: one reliable message the
	// controller's exchanges sent again.
	MetricMRPRetransmits = contract.MetricMRPRetransmits
	// MetricPairFailures is a counter: one failed pairing, a
	// [Controller.Pair] that returned an error.
	MetricPairFailures = contract.MetricPairFailures
	// MetricCASEUnresponsive is a counter: one CASE establishment that
	// retransmitted past its MRP budget unanswered.
	MetricCASEUnresponsive = contract.MetricCASEUnresponsive
	// MetricReachabilityProbes is a counter: one reachability probe run
	// of a peer, whatever its verdict.
	MetricReachabilityProbes = contract.MetricReachabilityProbes
	// MetricICDCheckInsMissed is a counter: one ICD Check-In expected
	// from a registered LIT peer and not received.
	MetricICDCheckInsMissed = contract.MetricICDCheckInsMissed
)

// count adds one to the counter name of the configured port, under ctx
// without its cancellation: the context of the operation that observed the
// event, the controller's handler base ([Controller.runValues]) when none
// did.
func (c *Controller) count(ctx context.Context, name string) {
	if c.metrics != nil {
		c.metrics.Counter(context.WithoutCancel(ctx), name, 1)
	}
}

// gauge sets the gauge name of the configured port, under ctx as count.
func (c *Controller) gauge(ctx context.Context, name string, value int64) {
	if c.metrics != nil {
		c.metrics.Gauge(context.WithoutCancel(ctx), name, value)
	}
}

// retransmitted is the exchanges' hook: one retransmission. The hook
// carries no context (a module-internal seam), so the count runs under
// the handler base.
func (c *Controller) retransmitted() { c.count(c.runValues(), MetricMRPRetransmits) }

// gaugeSessions sets sessions.open to the sessions of every peer — read
// from the set, so a peer that left takes its sessions with it.
func (c *Controller) gaugeSessions() {
	if c.metrics == nil {
		return
	}
	set := c.peerSet.Load()
	if set == nil {
		return
	}
	var n int64
	for _, p := range set.Peers() {
		n += int64(len(p.Sessions()))
	}
	c.gauge(c.runValues(), MetricSessionsOpen, n)
}
