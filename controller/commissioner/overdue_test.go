// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"context"
	"errors"
	"math"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/exchange"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// slowest are session parameters with the longest intervals the wire holds,
// some 49 days each.
func slowest() *sessionparams.Parameters {
	p := exchange.PeerParameters(nil)
	p.SessionIdleInterval, p.SessionActiveInterval = math.MaxUint32, math.MaxUint32
	return &p
}

// TestCommissionStepsPastTheCutOffAreBounded: a device that states the longest
// intervals and never acknowledges CommissioningComplete, which the caller's
// cancel does not reach, holds the flow for uncancelableWait. It counts as one
// that stopped responding, so it gets no end of the fail-safe either. One that
// withholds only what follows is commissioned.
func TestCommissionStepsPastTheCutOffAreBounded(t *testing.T) {
	t.Parallel()
	complete := func(f *flow) step {
		return step{number: 20, sub: 1, name: "GeneralCommissioning.Complete", run: f.completeCommissioning}
	}
	t.Run("CommissioningComplete", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			dev := newCancelDevice()
			f, clock := newPacedTestFlow(t, dev.handle, isCommand(gencomm.CmdCommissioningComplete), slowest())
			f.steps = []step{armStep(f), complete(f)}
			start := clock.Now()
			end, err := runDriven(t, clock, func() error { return f.execute(t.Context()) })
			var unresponsive *exchange.PeerUnresponsiveError
			if took := end.Sub(start); took > uncancelableWait || !errors.As(err, &unresponsive) || dev.expiries.Load() != 0 {
				t.Fatalf("after %v: %v, %d expiries; want a PeerUnresponsiveError within %v and none", took, err, dev.expiries.Load(), uncancelableWait)
			}
		})
	})
	t.Run("a step after it", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			dev := newCancelDevice()
			f, clock := newPacedTestFlow(t, dev.handle, isCommand(gencomm.CmdSetRegulatoryConfig), slowest())
			f.steps = []step{armStep(f), complete(f), regulatoryStep(f)}
			start := clock.Now()
			end, err := runDriven(t, clock, func() error { return f.execute(t.Context()) })
			if took := end.Sub(start); took > uncancelableWait || err == nil {
				t.Fatalf("after %v: %v; want the step's error within %v", took, err, uncancelableWait)
			}
		})
	})
}

// TestFailsafeEndIsBounded: a step that fails while the device withholds the
// acknowledgement of the command that ends the fail-safe returns within
// uncancelableWait, without a cancel of the caller.
func TestFailsafeEndIsBounded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := newCancelDevice()
		boom := errors.New("the step fails")
		f, clock := newPacedTestFlow(t, dev.handle, func(req imRequest) bool {
			expiry, ok := armRequest(req)
			return ok && expiry == 0
		}, slowest())
		f.steps = []step{armStep(f), {number: 8, sub: 1, name: "failing", run: func(context.Context) (stepResult, error) { return 0, boom }}}
		start := clock.Now()
		end, err := runDriven(t, clock, func() error { return f.execute(t.Context()) })
		if took := end.Sub(start); took > uncancelableWait || !errors.Is(err, boom) {
			t.Fatalf("after %v: %v; want the step's error within %v", took, err, uncancelableWait)
		}
	})
}

// TestCommissionStepReadEndsWithTheContext: a device that answers a step's read
// and withholds the acknowledgement of the status that ends it does not hold
// the flow past the caller's cancel.
func TestCommissionStepReadEndsWithTheContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dev := newCancelDevice()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f, clock := newPacedTestFlow(t, dev.handle, func(req imRequest) bool {
			if req.opcode != im.OpcodeStatusResponse {
				return false
			}
			cancel()
			return true
		}, slowest())
		f.steps = []step{readStep(f)}
		start := clock.Now()
		end, err := runDriven(t, clock, func() error { return f.execute(ctx) })
		if took := end.Sub(start); took > uncancelableWait || (err != nil && !errors.Is(err, context.Canceled)) {
			t.Fatalf("after %v: %v; want the cancel to end the wait", took, err)
		}
	})
}

// TestUncancelable: the caller's cancel does not reach the call, the bound
// does, and an error of the call's own passes.
func TestUncancelable(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	own := errors.New("the call's own")
	if v, err := uncancelable(ctx, newFakeClock(), func(ctx context.Context) (int, error) { return 7, errors.Join(ctx.Err(), own) }); v != 7 || !errors.Is(err, own) || errors.Is(err, context.Canceled) {
		t.Errorf("%d, %v; want 7 and the call's own error", v, err)
	}
	synctest.Test(t, func(t *testing.T) {
		clock := newFakeClock()
		start := clock.Now()
		end, err := runDriven(t, clock, func() error {
			_, err := uncancelable(t.Context(), clock, func(ctx context.Context) (struct{}, error) { <-ctx.Done(); return struct{}{}, ctx.Err() })
			return err
		})
		var unresponsive *exchange.PeerUnresponsiveError
		if !errors.As(err, &unresponsive) || end.Sub(start) != uncancelableWait {
			t.Errorf("after %v: %v; want a PeerUnresponsiveError after %v", end.Sub(start), err, uncancelableWait)
		}
	})
}
