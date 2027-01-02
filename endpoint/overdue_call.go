// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/sessionturn"
)

// The bounds of a peer's command or write in a cluster server, whose handler or
// host port may not come back.
const (
	// callTurn is how long the others wait for it: its session's next message, or the
	// next group message, and the reports of what its cluster changes meanwhile. Past
	// it the call is overdue and runs on beside them. It is above what a peer grants a
	// command that states no processing time (client/exchange
	// DefaultExpectedProcessingTime, 2 s).
	callTurn = 5 * time.Second

	// callLimit is the deadline of its context, which may end up to callTurn earlier
	// ([callDeadlines]). It is above the longest time a server may state for a command,
	// the 255 s of NetworkCommissioning's ScanMaxTimeSeconds and ConnectMaxTimeSeconds,
	// so no command that is under way is cut off. The context does not end with the handler: what a returned one left
	// running under it goes on to the same deadline.
	callLimit = 5 * time.Minute

	// maxOverdueCalls is how many calls of one server may be overdue at a time. Another
	// is answered BUSY and does not run: it would wait behind them, and a controller
	// that tries again and again would pile calls up without a bound.
	maxOverdueCalls = 8
)

// overdueCalls counts the overdue calls of an endpoint's servers.
type overdueCalls struct {
	mu sync.Mutex
	n  map[datatype.ClusterID]int
}

func (o *overdueCalls) add(cluster datatype.ClusterID, d int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n == nil {
		o.n = make(map[datatype.ClusterID]int, 1)
	}
	if o.n[cluster] += d; o.n[cluster] <= 0 {
		delete(o.n, cluster)
	}
}

func (o *overdueCalls) full(cluster datatype.ClusterID) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.n[cluster] >= maxOverdueCalls
}

// beginCall begins a peer's call of cluster's server at ep: of its command or its
// attribute, which what names in the log, with id. The server is called with callCtx, and
// end is called when it returned; the context lasts on ([callLimit]). ok is false when too
// many calls of the server are overdue ([maxOverdueCalls]): it is not called then.
//
// A call past [callTurn] is not cut off, as what it does at the host cannot be taken
// back: its turn is taken ([sessionturn.Overdue]), and its answer and its change
// follow when it returns. A call of the node itself has neither turn nor bound.
// matter.js awaits a handler without a bound: BD-Matter-Call-OverdueBounded.
func beginCall(ctx context.Context, ep *Endpoint, cluster datatype.ClusterID, what string, id uint32) (callCtx context.Context, end func(), ok bool) {
	if !contract.SubjectOf(ctx).IsPeer() {
		return ctx, func() {}, true
	}
	st := ep.endpointState()
	if st.overdue.full(cluster) {
		return ctx, nil, false
	}
	clk := clock.Or(st.clock)
	began := clock.MonotonicOf(clk)
	log := func(level slog.Level, msg string) {
		ep.logger().LogAttrs(ctx, level, msg,
			slog.Int("endpoint", int(ep.ID)), slog.Uint64("cluster", uint64(cluster)), slog.Uint64(what, uint64(id)),
			slog.Duration("running", clock.MonotonicOf(clk)-began))
	}
	var (
		mu             sync.Mutex
		overdue, ended bool
	)
	timer := clk.AfterFunc(callTurn, func() {
		mu.Lock()
		if ended {
			mu.Unlock()
			return
		}
		overdue = true
		st.overdue.add(cluster, 1)
		mu.Unlock()
		log(slog.LevelWarn, "matter.endpoint.call.overdue")
		sessionturn.Overdue(ctx)
	})
	return st.deadlines.context(ctx, clk), func() {
		timer.Stop()
		mu.Lock()
		defer mu.Unlock()
		ended = true
		if overdue {
			st.overdue.add(cluster, -1)
			log(slog.LevelInfo, "matter.endpoint.call.returned")
		}
	}, true
}
