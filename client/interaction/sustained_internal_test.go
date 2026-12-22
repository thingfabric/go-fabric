// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/icd"
)

// TestRetries: RetrySchedule.ts:28-60 over the sustain schedule — the base
// doubles, the jitter (floor of 0.25 × base × draw, in ms) is added, the
// sum is clamped to the hour; the zero configuration is 1 s, ×2.
func TestRetries(t *testing.T) {
	t.Parallel()
	r := defaultSustainRetries.Intervals(func() float64 { return 0 })
	want := []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	for i, w := range want {
		if got := next(r); got != w {
			t.Fatalf("interval %d = %v, want %v", i, got, w)
		}
	}
	j := defaultSustainRetries.Intervals(func() float64 { return 0.9999 })
	if got := next(j); got != 15*time.Second+3749*time.Millisecond {
		t.Fatalf("jittered first interval %v", got)
	}
	z := clock.RetrySchedule{}.Intervals(func() float64 { return 0.5 })
	if a, b := next(z), next(z); a != time.Second || b != 2*time.Second {
		t.Fatalf("defaults %v, %v", a, b)
	}
}

func next(r *clock.RetryIntervals) time.Duration {
	d, _ := r.Next()
	return d
}

// feedInWindow is a wakefulness provider whose peer is registered in the
// window between an established attempt's hold decision and its wait: nil
// until an attempt has gone out, nil once more for the first read after it
// (the hold decision), the fed wakefulness from then on.
type feedInWindow struct {
	mu        sync.Mutex
	w         *icd.PeerWakefulness
	attempted bool
	consumed  bool
}

func (p *feedInWindow) attempt(int) error {
	p.mu.Lock()
	p.attempted = true
	p.mu.Unlock()
	return nil
}

func (p *feedInWindow) get() *icd.PeerWakefulness {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.attempted {
		return nil
	}
	if !p.consumed {
		p.consumed = true
		return nil
	}
	return p.w
}

// TestSustainedHoldsWakefulnessFedAfterEstablishment: a registration fed
// after the hold decision of an established attempt but before its wait
// recreates the subscription, which then holds the wakefulness — no
// Check-In is reported due beside an active subscription. Before the fix
// the wait read the wakefulness a second time and waited for a mode flip
// of a wakefulness the subscription never held (the race job's hang in
// controller/client TestIcdClientParity/availability).
func TestSustainedHoldsWakefulnessFedAfterEstablishment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := &feedInWindow{}
		r := newICDRig(t, p.attempt)
		p.w = litWakefulness(r.fake)
		p.w.NoteActive()
		f := &feed{}
		r.start(p.get, f.on)
		settle()
		p.w.NoteActive()
		if due, ok := p.w.NextCheckInDue(); ok {
			t.Fatalf("Check-In due %v beside the subscription: the wakefulness fed in the window is not held", due)
		}
		r.wantAttempts(2)
		r.wantActive(true)
	})
}

// attemptsNow is the rig's attempt count once the loop has settled.
func (r *icdRig) attemptsNow() int {
	r.t.Helper()
	settle()
	a, _ := r.count()
	return a
}

// TestSustainedRetryScheduleSpansEstablishments: a peer that grants the
// subscription and drops it at once is re-subscribed on the retry
// schedule, not at once each time: the schedule lives across
// establishments and starts over only after a subscription that lasted
// its current interval. matter.js starts a new schedule per establishment
// loop (SustainedSubscription.ts:203 at effbe2151); the rule is this
// module's (review II, R2-P6-fsm-2110).
func TestSustainedRetryScheduleSpansEstablishments(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newICDRig(t, nil)
		r.start(nil, nil)
		r.wantAttempts(1)
		r.lose() // lasted nothing: wait the first interval
		if n := r.attemptsNow(); n != 1 {
			t.Fatalf("%d attempts at once after a subscription that lasted nothing, want 1", n)
		}
		r.advance(15 * time.Second)
		r.wantAttempts(2)
		r.lose() // the schedule continues: 30 s
		r.advance(15 * time.Second)
		if n := r.attemptsNow(); n != 2 {
			t.Fatalf("%d attempts 15 s into the second interval, want 2", n)
		}
		r.advance(15 * time.Second)
		r.wantAttempts(3)
		// A subscription that lasted the current interval (60 s) resets the
		// schedule and is replaced at once.
		r.advance(time.Minute)
		r.lose()
		r.wantAttempts(4)
		r.lose()
		if n := r.attemptsNow(); n != 4 {
			t.Fatalf("%d attempts at once after a reset schedule's first loss, want 4", n)
		}
		r.advance(15 * time.Second)
		r.wantAttempts(5)
	})
}

// TestSustainedRetryAfterAnOutageIsNotCarriedOver: the failed attempts of
// an outage do not count against the subscription that ends it: one lost a
// minute after it was established following an hour of failed attempts is
// re-subscribed at once, as both references do — matter.js starts the
// attempts' schedule per establishment (SustainedSubscription.ts:203 in the
// loop of :139 at effbe2151), connectedhomeip resets its retry count at
// every SubscribeResponse (src/app/ReadClient.cpp:1189 at 043d5633)
// (review II, R2-P6-fsm-2110, Fable F3).
func TestSustainedRetryAfterAnOutageIsNotCarriedOver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const failures = 10 // 15 s doubling: the last waits the hour
		r := newICDRig(t, func(n int) error {
			if n <= failures {
				return errTransient
			}
			return nil
		})
		r.start(nil, nil)
		for i := 0; r.attemptsNow() <= failures; i++ {
			if i > 2*failures {
				t.Fatalf("%d attempts after %d hours", r.attemptsNow(), i)
			}
			r.advance(time.Hour)
		}
		r.wantAttempts(failures + 1)
		r.wantActive(true)
		r.advance(time.Minute)
		r.lose()
		r.wantAttempts(failures + 2)
	})
}

// TestSustainRetriesMergeOverTheDefault: a request's Retries is merged
// field by field over the default sustained schedule, as matter.js
// RetrySchedule.Configuration merges a configuration over its defaults; a
// zero field stands for matter.js's absent key and takes the default's
// field, and NoMaximumInterval / NoJitter say "none" where a zero field
// cannot (review II, R3-api-3580, owner decision 566).
func TestSustainRetriesMergeOverTheDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   clock.RetrySchedule
		want clock.RetrySchedule
	}{
		{"zero", clock.RetrySchedule{}, defaultSustainRetries},
		{"an end is not read", clock.RetrySchedule{Timeout: time.Second, MaximumCount: 1}, defaultSustainRetries},
		{"initial only", clock.RetrySchedule{InitialInterval: 5 * time.Second}, clock.RetrySchedule{InitialInterval: 5 * time.Second, BackoffFactor: 2, MaximumInterval: time.Hour, JitterFactor: 0.25}},
		{"maximum only", clock.RetrySchedule{MaximumInterval: 10 * time.Minute}, clock.RetrySchedule{InitialInterval: 15 * time.Second, BackoffFactor: 2, MaximumInterval: 10 * time.Minute, JitterFactor: 0.25}},
		{"backoff and jitter", clock.RetrySchedule{BackoffFactor: 3, JitterFactor: 0.5}, clock.RetrySchedule{InitialInterval: 15 * time.Second, BackoffFactor: 3, MaximumInterval: time.Hour, JitterFactor: 0.5}},
		{"none", clock.RetrySchedule{MaximumInterval: NoMaximumInterval, JitterFactor: NoJitter}, clock.RetrySchedule{InitialInterval: 15 * time.Second, BackoffFactor: 2, MaximumInterval: NoMaximumInterval, JitterFactor: NoJitter}},
	} {
		if got := sustainRetries(SubscribeRequest{Retries: tc.in}); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}

	// "None" reaches the schedule: no cap at the default's hour, no
	// jitter at a draw near 1.
	r := sustainRetries(SubscribeRequest{Retries: clock.RetrySchedule{
		InitialInterval: 40 * time.Minute, MaximumInterval: NoMaximumInterval, JitterFactor: NoJitter,
	}}).Intervals(func() float64 { return 0.9999 })
	if a, b := next(r), next(r); a != 40*time.Minute || b != 80*time.Minute {
		t.Fatalf("no maximum, no jitter: %v, %v", a, b)
	}
	// Without them the default's hour and quarter of jitter hold.
	m := sustainRetries(SubscribeRequest{Retries: clock.RetrySchedule{InitialInterval: 40 * time.Minute}}).Intervals(func() float64 { return 0.5 })
	if a, b := next(m), next(m); a != 45*time.Minute || b != time.Hour {
		t.Fatalf("merged: %v, %v", a, b)
	}
}
