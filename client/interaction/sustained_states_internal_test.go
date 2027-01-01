// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	clientpeer "thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/interactionseam"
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
		r.c.attemptHook = func(ctx context.Context, req SubscribeRequest, opts clientpeer.ExchangeOptions) (*Subscription, error) {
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

// TestSustainedLossIsToldBeforeAMissedCheckIn: while a subscription holds a
// registered peer's wakefulness no Check-In is missed, so one that was due
// meanwhile is missed when the loss releases the hold. Whoever is told then
// finds the subscription lost, and the host has been told so: with the
// subscription still active the peer would count as connected.
func TestSustainedLossIsToldBeforeAMissedCheckIn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newICDRig(t, nil)
		w := litWakefulness(r.fake)
		type seen struct{ active, told bool }
		var got []seen
		w.OnCheckInMissed(func() { got = append(got, seen{r.sub.Active(), r.dips()}) })
		r.start(fixed(w), nil)
		w.NoteActive()
		r.wantActive(true)
		r.advance(2 * time.Hour) // the Check-In is due, the hold keeps it from being missed
		if len(got) != 0 {
			t.Fatalf("%d Check-Ins missed under the subscription's hold, want none", len(got))
		}
		r.resetEmissions()
		r.lose()
		settle()
		if want := []seen{{active: false, told: true}}; !slices.Equal(got, want) {
			t.Errorf("at the missed Check-In %+v, want %+v", got, want)
		}
		r.wantActive(false)
	})
}

// TestSustainedAttemptRequests: what each attempt asks. The first goes out as
// asked. RefreshRequest rewrites every later one: a retry's from the attempt
// before it, the one after a loss from the request as asked. A network the
// caller pinned stays, but for the attempt that follows a change of the peer's
// operating mode. A peer is probed after a loss only.
func TestSustainedAttemptRequests(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const pinned = "pinned"
		type asked struct {
			paths   int
			network string
			probes  int
		}
		var got []asked
		r := newICDRig(t, func(n int) error {
			if n == 2 || n == 3 {
				return errTransient
			}
			return nil
		})
		attempt := r.c.attemptHook
		r.c.attemptHook = func(ctx context.Context, req SubscribeRequest, opts clientpeer.ExchangeOptions) (*Subscription, error) {
			got = append(got, asked{len(req.Attributes), opts.Network, r.prov.probeCount()})
			return attempt(ctx, req, opts)
		}
		w := sitWakefulness(r.fake)
		node := interactionseam.SustainNode{Wakefulness: fixed(w)}
		sub, err := r.c.Subscribe(interactionseam.WithNode(context.Background(), node), SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{{}},
			Network:    pinned,
			Sustain: &SustainOptions{RefreshRequest: func(req SubscribeRequest) SubscribeRequest {
				req.Attributes = append(slices.Clone(req.Attributes), im.ConcreteAttributePath{})
				return req
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { sub.Close(); <-sub.Done() }()
		settle()
		r.advance(time.Hour) // it lasted: replaced at once
		r.lose()
		r.advance(15 * time.Second)
		r.advance(30 * time.Second)
		w.NoteActive()
		w.SetRequiresAwait(true)
		settle()
		w.NoteActive()
		settle()
		want := []asked{
			{1, pinned, 0},
			{2, pinned, 1},
			{3, pinned, 1},
			{4, pinned, 1},
			{2, clientpeer.NetworkICDLit, 1},
		}
		if !slices.Equal(got, want) {
			t.Errorf("attempts\n%+v\nwant\n%+v", got, want)
		}
	})
}

// TestSustainedSeesAModeChangeWhileTellingActive: a change of the peer's
// operating mode while the host is told that the subscription is active
// recreates the subscription, as one a moment later does.
func TestSustainedSeesAModeChangeWhileTellingActive(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newICDRig(t, nil)
		w := sitWakefulness(r.fake)
		w.NoteActive()
		told := false
		node := interactionseam.SustainNode{Wakefulness: fixed(w)}
		sub, err := r.c.Subscribe(interactionseam.WithNode(context.Background(), node), SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{{}},
			Sustain: &SustainOptions{ActiveChanged: func(context.Context, bool) {
				if !told {
					told = true
					w.SetOperatingMode(true, true)
				}
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { sub.Close(); <-sub.Done() }()
		r.wantAttempts(2)
	})
}

// TestSustainedAsksAPeerThatMissedItsCheckIn: a peer that is awaited and never
// heard of is asked all the same once its Check-In was missed, and again a
// whole wait later.
func TestSustainedAsksAPeerThatMissedItsCheckIn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newICDRig(t, func(n int) error {
			if n < 2 {
				return errTransient
			}
			return nil
		})
		r.start(fixed(litWakefulness(r.fake)), nil)
		r.advance(minCheckInWait - time.Second)
		r.wantAttempts(0)
		r.advance(time.Second)
		r.wantAttempts(1)
		r.advance(minCheckInWait - time.Second)
		r.wantAttempts(1)
		r.advance(time.Second)
		r.wantAttempts(2)
		r.wantActive(true)
	})
}

// TestSustainedWaitsForTheIdlePeriodOfThePeer: a peer that sleeps for longer
// than the least wait is not asked before it was due.
func TestSustainedWaitsForTheIdlePeriodOfThePeer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newICDRig(t, nil)
		w := litWakefulness(r.fake)
		w.SetTimings(icd.Timings{ActiveModeThreshold: 5 * time.Second, IdleModeDuration: time.Hour})
		r.start(fixed(w), nil)
		r.advance(time.Hour)
		r.wantAttempts(0)
		r.advance(time.Minute)
		r.wantAttempts(1)
	})
}

// TestSustainedPauseEndsWithASession: a session the peer gains ends the pause
// after a failed attempt, but not before the first interval of the schedule is
// over; and the schedule goes on growing.
func TestSustainedPauseEndsWithASession(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newICDRig(t, func(int) error { return errTransient })
		r.start(fixed(sitWakefulness(r.fake)), nil)
		r.wantAttempts(1)
		r.advance(15 * time.Second) // the first pause
		r.wantAttempts(2)
		r.prov.gainSession()
		r.advance(14 * time.Second)
		r.wantAttempts(2)
		r.advance(time.Second)
		r.wantAttempts(3) // where the pause is 30 s
		r.advance(50 * time.Second)
		r.wantAttempts(3)
		r.prov.gainSession()
		r.wantAttempts(4) // where it is 60 s
		r.advance(119 * time.Second)
		r.wantAttempts(4)
		r.advance(time.Second)
		r.wantAttempts(5)
	})
}
