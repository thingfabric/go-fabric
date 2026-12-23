// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
)

// TestContactAttemptEnds: how an attempt may end, what its failure is told
// as, and with what the next attempt begins — for an attempt of either phase.
func TestContactAttemptEnds(t *testing.T) {
	t.Parallel()
	silence, other := error(&exchange.PeerUnresponsiveError{}), errors.New("other")
	type ending struct {
		name string
		do   func(a *contactAttempt) contactOutcome
		// first and refreshing are the outcomes in the two phases; counts:
		// the transmissions go into the next attempt.
		first, refreshing contactOutcome
		counts            bool
	}
	for _, e := range []ending{
		{"silence", func(a *contactAttempt) contactOutcome { return a.fail(silence) }, contactSwitched, contactRefreshed, true},
		{"silence after an answer", func(a *contactAttempt) contactOutcome { a.onReceive(); return a.fail(silence) }, "", "", false},
		{"another error", func(a *contactAttempt) contactOutcome { return a.fail(other) }, "", "", false},
		{"disposed", func(a *contactAttempt) contactOutcome { a.dispose(); return a.fail(silence) }, "", "", false},
		{"kicked, silence", func(a *contactAttempt) contactOutcome { a.restart(); return a.fail(silence) }, contactRestarted, contactRestarted, false},
		{"kicked, another error", func(a *contactAttempt) contactOutcome { a.restart(); return a.fail(other) }, "", "", false},
		{"kicked, answered", func(a *contactAttempt) contactOutcome { a.restart(); a.onReceive(); return a.fail(silence) }, "", "", false},
		{"disposed, then kicked", func(a *contactAttempt) contactOutcome { a.dispose(); a.restart(); return a.fail(silence) }, "", "", false},
		{"silence twice", func(a *contactAttempt) contactOutcome { o := a.fail(silence); a.fail(silence); a.dispose(); return o }, contactSwitched, contactRefreshed, true},
	} {
		t.Run(e.name, func(t *testing.T) {
			t.Parallel()
			timing := DefaultTiming()
			s := newInitialContactSchedule(timing, nil)
			begin := func(sent int) *contactAttempt {
				t.Helper()
				a, err := s.begin(false)
				if err != nil {
					t.Fatal(err)
				}
				longest := timing.MaxDelayBetweenInitialContactRetries
				limit, transmissions := longest, -1
				if sent > 0 {
					limit, transmissions = 0, transmissionsPerRefresh
				}
				if a.isRefresh != (sent > 0) || a.backoffOffset != sent || a.maxTransmissions != transmissions ||
					a.retransmissionTimeLimit != limit || a.maxRetransmissionTime != longest || a.initialRetransmissionTime != 0 {
					t.Fatalf("after %d transmissions the attempt is %+v", sent, a)
				}
				return a
			}
			a := begin(0)
			a.onSend(2)
			if got := e.do(a); got != e.first {
				t.Fatalf("first phase: outcome %q, want %q", got, e.first)
			}
			if e.counts {
				begin(3).dispose()
			} else {
				begin(0).dispose()
			}
			a = begin(0)
			a.onSend(4)
			a.fail(silence)
			a = begin(5)
			if _, err := s.begin(false); !errors.Is(err, errAttemptOpen) {
				t.Fatalf("a second open attempt: %v", err)
			}
			a.onSend(1)
			if got := e.do(a); got != e.refreshing {
				t.Fatalf("refreshing: outcome %q, want %q", got, e.refreshing)
			}
			if e.counts {
				begin(7)
			} else {
				begin(0)
			}
		})
	}
}

// TestUnresponsiveIsToldOncePerContact: the count of Sigma1 repetitions that
// calls a peer unresponsive runs over the attempts, is told once, and begins
// anew after an attempt that did not end in silence.
func TestUnresponsiveIsToldOncePerContact(t *testing.T) {
	t.Parallel()
	told := 0
	s := newInitialContactSchedule(DefaultTiming(), func() { told++ })
	begin := func() *contactAttempt {
		t.Helper()
		a, err := s.begin(false)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	for round := 1; round <= 2; round++ {
		a := begin()
		a.onSend(exchange.MaxTransmissions)
		if told != round-1 {
			t.Fatalf("round %d: told %d times too early", round, told)
		}
		a.fail(&exchange.PeerUnresponsiveError{Waited: time.Second})
		a.onSend(9) // over: counts for nothing
		a = begin()
		a.onSend(0)
		a.onSend(1)
		if told != round {
			t.Fatalf("round %d: told %d times", round, told)
		}
		a.onReceive()
		a.dispose()
	}
	a := begin()
	a.onReceive()
	a.onSend(exchange.MaxTransmissions + 1)
	if told != 2 {
		t.Fatalf("told %d times; what is sent after an answer does not count", told)
	}
}
