// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction

import (
	"context"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/icd"
)

// TestSustainedKeepsTheSubscriptionOfAPeerThatStoppedRequiringAwait: an attempt
// fails while the peer requires awaiting, and the peer stops requiring it
// before the subscription parks for the next wake. The attempt after the
// bounded delay ([SITRetryInterval]) is kept: it was given up for another, and
// that one again, without a pause.
func TestSustainedKeepsTheSubscriptionOfAPeerThatStoppedRequiringAwait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const enough = 5
		var lit, sit *icd.PeerWakefulness
		failed, asked := false, false
		r := newICDRig(t, func(n int) error {
			if n == 1 {
				failed = true
				return errTransient
			}
			if n > enough { // a loop that does not settle: a failure lets it end
				return errTransient
			}
			return nil
		})
		lit, sit = litWakefulness(r.fake), sitWakefulness(r.fake)
		lit.NoteActive()
		r.start(func() *icd.PeerWakefulness {
			switch {
			case !failed:
				return lit
			case !asked: // what the failed attempt asks
				asked = true
				return lit
			}
			return sit
		}, nil)
		r.advance(SITRetryInterval)
		r.wantAttempts(2)
		r.wantActive(true)
	})
}

// TestSustainedForgetsASubscriptionClosedAtOnce: a subscription the peer drops
// before the attempt that made it has returned is a loss as any other. It
// leaves no id and no hold on the peer's wakefulness.
func TestSustainedForgetsASubscriptionClosedAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newICDRig(t, func(n int) error {
			if n > 1 {
				return errTransient
			}
			return nil
		})
		attempt := r.c.attemptHook
		r.c.attemptHook = func(ctx context.Context, req SubscribeRequest, opts ExchangeOptions) (*Subscription, error) {
			inner, err := attempt(ctx, req, opts)
			if err == nil {
				inner.Close()
			}
			return inner, err
		}
		w := litWakefulness(r.fake)
		w.NoteActive()
		r.start(fixed(w), nil)
		r.wantAttempts(2) // the second fails, and the peer's next wake is awaited
		r.wantActive(false)
		if id := r.sub.ID(); id != NoSubscription {
			t.Errorf("the subscription still has the id %d", id)
		}
		w.NoteActive()
		if _, ok := w.NextCheckInDue(); !ok {
			t.Error("the wakefulness is still held")
		}
	})
}
