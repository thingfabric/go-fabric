// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/sessionturn"
)

const (
	// settleGrace is how long a request waits for its changes to be told while
	// it holds its session's turn. A listener that returns as it should costs
	// the session no order; past it the session's next message is handled
	// beside the rest of the request. The same trade, a pause against a session
	// that stands still, has the same value where a datagram waits for a group
	// message (transport/udp maxBarrierWait).
	settleGrace = 250 * time.Millisecond

	// settleBound is how long one request waits in all, whatever it holds and
	// however many commands or writes it carries. It is the time a peer grants
	// a request's processing beyond the transport's retransmissions when the
	// request states none (client/exchange DefaultExpectedProcessingTime): a
	// listener that waits for the answer to a request of its own, which waits
	// for that listener, still gets it in time.
	settleBound = 2 * time.Second
)

// settling is one request's wait for its changes to be told, over all its
// commands and writes.
type settling struct {
	mu     sync.Mutex
	waited time.Duration
}

// settleChanges waits, for a peer's request, until the changes srv made were
// told ([contract.ChangeSettler]): srv's own goroutine told them already unless
// another one was telling an earlier change. Afterwards the command's commit in
// the bridge counts them as the command's, and the response does not leave before
// them. A call of the node itself does not wait: it may come from a listener,
// which would wait for itself.
//
// The caller holds no lock, but its session's turn: the listener may wait for a
// message of that session. So the request gives the turn up after [settleGrace]
// and waits no longer than [settleBound] in all; one that must keep its turn
// ([sessionturn.Keep], [sessionturn.KeepWhileDue]) ends its wait with the grace. A wait that ended leaves the
// change to the goroutine that tells it: the response, and the advance of the
// cluster's DataVersion for the command, may then come before it. The commit in the
// bridge has ended by then and cannot count the change, so the version advances once
// more when the change is told: a peer whose filter names the version of the command
// reads the cluster again, and misses nothing.
//
// It waits as well for a request that changed nothing. What a command changed is
// not only what its server told under the command's context — a host port may have
// set the server meanwhile, under a context of the host's —, so the server cannot
// say whether anything in its queue is the request's.
func (d *TopologyDispatcher) settleChanges(ctx context.Context, ep *Endpoint, srv contract.ClusterServer) {
	settler, ok := srv.(contract.ChangeSettler)
	if !ok || !contract.SubjectOf(ctx).IsPeer() {
		return
	}
	s := d.settling
	if s == nil {
		s = &settling{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	clk := clock.Or(ep.endpointState().clock)
	if s.wait(ctx, clk, settler, settleGrace) && sessionturn.Leave(ctx) {
		s.wait(ctx, clk, settler, settleBound)
	}
}

// wait lets settler settle until the request has waited for until, and reports
// whether that time ended the wait or had ended before.
func (s *settling) wait(ctx context.Context, clk clock.Clock, settler contract.ChangeSettler, until time.Duration) (over bool) {
	if s.waited >= until {
		return true
	}
	bounded, cancel := clock.WithTimeout(ctx, clk, until-s.waited)
	defer cancel()
	start := clock.MonotonicOf(clk)
	settler.SettleChanges(bounded)
	s.waited += clock.MonotonicOf(clk) - start
	if bounded.Err() == nil || ctx.Err() != nil {
		return false
	}
	s.waited = until
	return true
}
