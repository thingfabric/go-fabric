// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package handshake

import (
	"context"
	"errors"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// committedWait is how long the steps of a handshake that the caller's cancel
// does not reach wait for the peer in all: a PASE handshake from Pake3 on, and
// the status report that ends a handshake. The peer states the intervals that
// pace them, up to [sessionparams.MaxUnauthenticatedInterval], and without a
// bound of their own one message it does not acknowledge holds the call for
// half a day.
//
// The number is this module's judgement, the one the commissioner takes for its
// own requests of this kind (controller/commissioner/overdue.go).
const committedWait = 5 * time.Minute

// errOverdue is the cause of a context committedWait ended.
var errOverdue = errors.New("handshake: the peer did not answer in time")

// committed runs call under ctx without its cancel, for at most committedWait
// on mgr's clock. A peer silent for that long is one that stopped responding:
// the error is the exchange's for a message never acknowledged.
func committed(ctx context.Context, mgr *exchange.Manager, call func(context.Context) error) error {
	bounded, cancel := clock.WithTimeoutCause(context.WithoutCancel(ctx), managerClock(mgr), committedWait, errOverdue)
	defer cancel()
	err := call(bounded)
	// A context derived from one on a clock of a host's own ends as canceled.
	ended := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
	if ended && errors.Is(context.Cause(bounded), errOverdue) {
		return &exchange.PeerUnresponsiveError{Waited: committedWait}
	}
	return err
}

// sendCommittedStatus is sendStatus as a [committed] step.
func sendCommittedStatus(ctx context.Context, mgr *exchange.Manager, x *exchange.Exchange, general mrp.GeneralStatusCode, code mrp.SecureChannelStatusCode) error {
	return committed(ctx, mgr, func(ctx context.Context) error { return sendStatus(ctx, x, general, code) })
}
