// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"log/slog"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/metriclabel"
)

// The named metric set the controller reports to [Config].Metrics — the
// contract's names, here so a host reads them where it configures the
// port. docs/guides/observability.md tables them with their sources.
const (
	// MetricSessionsOpen is a gauge: the secure sessions of the
	// controller's peers, per fabric index and session type, set whenever
	// one is established or leaves its peer.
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

// count adds one to the counter name of the attribute set attrs
// ([contract.MetricAttributeKeys]) of the configured port, under ctx
// without its cancellation: the context of the operation that observed
// the event, the controller's handler base ([Controller.runValues]) when
// none did.
func (c *Controller) count(ctx context.Context, name string, attrs ...slog.Attr) {
	if c.metrics != nil {
		c.metrics.Counter(context.WithoutCancel(ctx), name, 1, attrs...)
	}
}

// retransmitted is the exchanges' hook: one retransmission on s, of its
// session type ([metriclabel.Unknown] for none). The hook carries no
// context (a module-internal seam), so the count runs under the handler
// base.
func (c *Controller) retransmitted(s *exchange.Session) {
	if c.metrics == nil {
		return
	}
	c.count(c.runValues(), MetricMRPRetransmits, metriclabel.Session(sessionTypeOf(s))...)
}

// gaugeSessions sets sessions.open to the sessions of every peer, one
// level per (fabric index, session type) — read from the set, so a peer
// that left takes its sessions with it; a set that emptied reads 0. The
// fabric index is the controller's own index of the fabric the session
// runs on ([exchange.Session.FabricIndex]).
func (c *Controller) gaugeSessions() {
	if c.metricsPort == nil {
		return
	}
	set := c.peerSet.Load()
	if set == nil {
		return
	}
	c.sessionsOpen.Set(c.runValues(), c.metricsPort, MetricSessionsOpen, func() []metriclabel.Level {
		type group struct {
			fabric datatype.FabricIndex
			typ    metriclabel.SessionType
		}
		counts := map[group]int64{}
		var order []group
		for _, p := range set.Peers() {
			for _, s := range p.Sessions() {
				g := group{fabric: s.FabricIndex(), typ: sessionTypeOf(s)}
				if counts[g] == 0 {
					order = append(order, g)
				}
				counts[g]++
			}
		}
		levels := make([]metriclabel.Level, 0, len(order))
		for _, g := range order {
			levels = append(levels, metriclabel.Level{Attrs: metriclabel.FabricSession(g.fabric, g.typ), Value: counts[g]})
		}
		return levels
	})
}

// sessionTypeOf is the metrics' type of the client session s
// ([metriclabel.OfSession]); Unknown for none.
func sessionTypeOf(s *exchange.Session) metriclabel.SessionType {
	if s == nil {
		return metriclabel.Unknown
	}
	return metriclabel.OfSession(s.IsSecure(), s.AuthMode())
}
