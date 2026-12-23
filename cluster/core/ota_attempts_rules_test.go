// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
)

var otaRulesStart = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// otaRulePeer is the requestor of the rule tests, otaOtherPeer another of its
// fabric.
var (
	otaRulePeer  = OTAPeer{FabricIndex: 1, NodeID: 7}
	otaOtherPeer = OTAPeer{FabricIndex: 1, NodeID: 8}
)

func newRuleAttempts() (*OTAUpdateAttempts, *clocktest.Fake) {
	clk := clocktest.New(otaRulesStart)
	return NewOTAUpdateAttempts(OTAUpdateAttemptsConfig{Clock: clk}), clk
}

// offerTo is a requestor's answered offer of version under token.
func offerTo(t *testing.T, s *OTAUpdateAttempts, peer OTAPeer, token byte, version uint32) *OTAUpdateAttempt {
	t.Helper()
	a := s.Begin(peer)
	if !s.OfferUpdate(a, []byte{token, 0, 0, 0, 0, 0, 0, 0}, version) {
		t.Fatal("no offer")
	}
	s.AnswerAttempt(a)
	return a
}

// ruleTransfer is a running transfer of otaRulePeer.
type ruleTransfer struct {
	session datatype.SessionID
	last    time.Time
}

func (r ruleTransfer) Peer() bdx.Peer {
	return bdx.Peer{FabricIndex: otaRulePeer.FabricIndex, NodeID: otaRulePeer.NodeID, SessionID: r.session}
}
func (r ruleTransfer) LastActivity() time.Time { return r.last }

// TestOTAUpdateAttemptsAdmitQueryRows holds the admission table on the rule
// alone, with the sessions' activity known and with the transfer's last block
// in its place.
func TestOTAUpdateAttemptsAdmitQueryRows(t *testing.T) {
	t.Parallel()
	const transferSession, otherSession = datatype.SessionID(10), datatype.SessionID(11)
	type row struct {
		offer    bool          // the requestor has an answered offer
		after    time.Duration // before the query arrives
		transfer bool
		session  datatype.SessionID // of the query
		// activity: when the two sessions were active last, before the query;
		// nil without a function
		activity map[datatype.SessionID]time.Duration
		want     OTAAdmission // Running is judged by running
		running  bool
		ended    bool // the offer ended
	}
	known := func(transfer, query time.Duration) map[datatype.SessionID]time.Duration {
		return map[datatype.SessionID]time.Duration{transferSession: transfer, otherSession: query}
	}
	restart := OTAAdmission{CancelTransfer: true, NodeRestarted: true}
	for name, r := range map[string]row{
		"0: a stale offer ends":                    {offer: true, after: 2 * time.Hour, session: otherSession, want: OTAAdmission{Admitted: true}, ended: true},
		"1: neither offer nor transfer":            {session: otherSession, want: OTAAdmission{Admitted: true}},
		"1a: orphaned, older session":              {transfer: true, session: otherSession, activity: known(time.Minute, 0), want: restart},
		"1a: orphaned, session as recent":          {transfer: true, session: otherSession, activity: known(0, 0), want: OTAAdmission{CancelTransfer: true}},
		"1a: orphaned, the same session":           {transfer: true, session: transferSession, activity: known(0, 0), want: OTAAdmission{CancelTransfer: true}},
		"1a: orphaned, same session, last block":   {transfer: true, session: transferSession, want: OTAAdmission{CancelTransfer: true}},
		"1a: orphaned, other session, last block":  {transfer: true, session: otherSession, want: restart},
		"2, 3: an offer without a transfer":        {offer: true, session: otherSession, want: OTAAdmission{Admitted: true}, running: true, ended: true},
		"4: the transfer's own session":            {offer: true, transfer: true, session: transferSession, want: OTAAdmission{}, running: true},
		"4: a session no younger":                  {offer: true, transfer: true, session: otherSession, activity: known(0, time.Minute), want: OTAAdmission{}, running: true},
		"5: a younger session":                     {offer: true, transfer: true, session: otherSession, activity: known(time.Minute, 0), want: restart, running: true},
		"5: another session, last block":           {offer: true, transfer: true, session: otherSession, want: restart, running: true},
		"5: a session the function does not know":  {offer: true, transfer: true, session: 99, activity: known(0, 0), want: restart, running: true},
		"1a: orphaned, session function knows not": {transfer: true, session: 99, activity: known(0, 0), want: restart},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, clk := newRuleAttempts()
			var offer *OTAUpdateAttempt
			if r.offer {
				offer = offerTo(t, s, otaRulePeer, 1, 2)
			}
			clk.Advance(r.after + time.Minute)
			now := clk.Now()
			var activity func(datatype.SessionID) (time.Time, bool)
			if r.activity != nil {
				activity = func(id datatype.SessionID) (time.Time, bool) {
					ago, ok := r.activity[id]
					return now.Add(-ago), ok
				}
			}
			var got OTAAdmission
			if r.transfer {
				got = s.decideQuery(otaRulePeer, r.session, ruleTransfer{transferSession, now.Add(-time.Second)}, activity, now)
			} else {
				got = s.decideQuery(otaRulePeer, r.session, nil, activity, now)
			}
			if (got.Running != nil) != r.running || got.Running != nil && got.Running != offer {
				t.Errorf("Running = %v, want the offer: %t", got.Running, r.running)
			}
			got.Running = nil
			if got != r.want {
				t.Errorf("decideQuery = %+v, want %+v", got, r.want)
			}
			if offer != nil && offer.Ended() != r.ended {
				t.Errorf("the offer ended: %t, want %t", offer.Ended(), r.ended)
			}
		})
	}
}

// TestOTAUpdateAttemptsApplyTable holds the apply table: which request is
// allowed, on which attempt, and what the peer's other offers become.
func TestOTAUpdateAttemptsApplyTable(t *testing.T) {
	t.Parallel()
	const known, unknown = byte(1), byte(9)
	for name, tc := range map[string]struct {
		before  func(s *OTAUpdateAttempts)
		token   byte
		version uint32
		allowed bool
		attempt string // "offer", "new" or "" for none
	}{
		"unknown token, version 0":     {token: unknown, attempt: ""},
		"unknown token, a version":     {token: unknown, version: 3, allowed: true, attempt: "new"},
		"another version than offered": {token: known, version: 3, attempt: "offer"},
		"the offered version":          {token: known, version: 2, allowed: true, attempt: "offer"},
		"version 0 names the offer":    {token: known, allowed: true, attempt: "offer"},
		"the apply right was taken": {
			before: func(s *OTAUpdateAttempts) { s.RemoveConsent(otaRulePeer, 2, false) }, token: known, version: 2, attempt: "offer",
		},
		"taken for another version": {
			before: func(s *OTAUpdateAttempts) { s.RemoveConsent(otaRulePeer, 1, false) }, token: known, version: 2, allowed: true, attempt: "offer",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := newRuleAttempts()
			offer := offerTo(t, s, otaRulePeer, known, 2)
			other := offerTo(t, s, otaOtherPeer, known, 2)
			if tc.before != nil {
				tc.before(s)
			}
			d := s.ApplyUpdate(otaRulePeer, []byte{tc.token, 0, 0, 0, 0, 0, 0, 0}, tc.version, time.Minute)
			a, allowed := d.Attempt, d.Allowed
			got := "new"
			switch a {
			case nil:
				got = ""
			case offer:
				got = "offer"
			}
			if allowed != tc.allowed || got != tc.attempt {
				t.Errorf("ApplyUpdate = %q, %t, want %q, %t", got, allowed, tc.attempt, tc.allowed)
			}
			if a != nil {
				status, delay := OTAUpdateCancelled, time.Duration(0)
				if allowed {
					status, delay = OTAUpdateApplying, time.Minute
				}
				if a.Status() != status || a.ApplyDelay() != delay || d.Previous != OTAUpdateQuerying {
					t.Errorf("recorded %v with %v after %v, want %v with %v", a.Status(), a.ApplyDelay(), d.Previous, status, delay)
				}
			}
			// A new attempt answers the requestor's others.
			if offer.Ended() != (tc.attempt == "new") || other.Ended() {
				t.Errorf("the offer ended: %t, another requestor's: %t", offer.Ended(), other.Ended())
			}
		})
	}
}

// TestOTAUpdateAttemptsPlainEndIsNotTaken: what a rule ends with EndAttempt is
// the owner's to take, once; an attempt that ends as applied or failed, for a removed
// consent, with its requestor or with the owner is not.
func TestOTAUpdateAttemptsPlainEndIsNotTaken(t *testing.T) {
	t.Parallel()
	s, _ := newRuleAttempts()
	applied := offerTo(t, s, otaRulePeer, 1, 2)
	if s.UpdateApplied(otaRulePeer, applied.Token()) != applied || applied.Status() != OTAUpdateDone {
		t.Fatal("the attempt of the token is not Done")
	}
	querying := s.Begin(otaRulePeer)
	s.RemoveConsent(otaRulePeer, 0, true)
	if !applied.Ended() || !querying.Ended() || len(s.TakeEnded()) != 0 {
		t.Error("a plain end is the owner's to take")
	}
	s.Fail(offerTo(t, s, otaRulePeer, 1, 2))
	s.Begin(otaRulePeer)
	s.ForgetPeer(otaRulePeer)
	s.Begin(otaRulePeer)
	s.EndAll()
	if len(s.TakeEnded()) != 0 || len(s.All()) != 0 {
		t.Error("the end of a failed, a forgotten or a closed owner's attempt is the owner's to take")
	}
	ended := offerTo(t, s, otaRulePeer, 1, 2)
	s.EndAttempt(ended)
	s.EndAttempt(ended)
	if got := s.TakeEnded(); !slices.Equal(got, []*OTAUpdateAttempt{ended}) || len(s.TakeEnded()) != 0 {
		t.Errorf("taken %v, want the ended attempt once", got)
	}
	if len(s.All()) != 0 {
		t.Errorf("%d attempts run", len(s.All()))
	}
}

// TestOTAUpdateAttemptsBeginEndsOldestOfFabric: the attempt that is one too
// many for a fabric ends the one active longest ago, of that fabric alone.
func TestOTAUpdateAttemptsBeginEndsOldestOfFabric(t *testing.T) {
	t.Parallel()
	s, clk := newRuleAttempts()
	elsewhere := s.Begin(OTAPeer{FabricIndex: 2, NodeID: 1})
	attempts := make([]*OTAUpdateAttempt, 0, otaAttemptsPerFabric)
	for i := range otaAttemptsPerFabric {
		clk.Advance(time.Second)
		attempts = append(attempts, s.Begin(OTAPeer{FabricIndex: 1, NodeID: datatype.NodeID(100 + i)}))
	}
	clk.Advance(time.Second)
	attempts[0].Touch()
	s.Begin(otaRulePeer)
	for i, a := range attempts {
		if a.Ended() != (i == 1) {
			t.Errorf("attempt %d ended: %t", i, a.Ended())
		}
	}
	if elsewhere.Ended() {
		t.Error("another fabric's attempt ended")
	}
	if got := s.TakeEnded(); !slices.Equal(got, attempts[1:2]) {
		t.Errorf("taken %v", got)
	}
}

// TestOTAUpdateAttemptsAdmitQueryUnknownSessionIsBusy: a query that names no
// session is not taken for a restart: while a transfer runs, it is answered
// Busy and the transfer goes on, with an offer and without one.
func TestOTAUpdateAttemptsAdmitQueryUnknownSessionIsBusy(t *testing.T) {
	t.Parallel()
	for name, offered := range map[string]bool{"an offer": true, "orphaned": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, clk := newRuleAttempts()
			var offer *OTAUpdateAttempt
			if offered {
				offer = offerTo(t, s, otaRulePeer, 1, 2)
			}
			transfer := ruleTransfer{10, clk.Now()}
			clk.Advance(time.Minute)
			cancelled := false
			owner := OTAQueryAdmission{
				Lock: func() {}, Unlock: func() {}, Cancel: func() error { cancelled = true; return nil },
				Transfer: func() OTATransfer { return transfer },
			}
			if s.AdmitQuery(otaRulePeer, 0, owner) || cancelled || offer != nil && offer.Ended() {
				t.Errorf("admitted, or cancelled the transfer: %t, or ended the offer", cancelled)
			}
			owner.Transfer = func() OTATransfer { return nil }
			if !s.AdmitQuery(otaRulePeer, 0, owner) {
				t.Error("not admitted without a transfer")
			}
		})
	}
}

// TestOTAUpdateAttemptsBeginEndsTheAskersOwnFirst: a requestor whose attempts fill
// its fabric's share loses its own oldest one to the next, not another
// requestor's older one.
func TestOTAUpdateAttemptsBeginEndsTheAskersOwnFirst(t *testing.T) {
	t.Parallel()
	s, clk := newRuleAttempts()
	other := s.Begin(otaOtherPeer) // the oldest of the fabric
	own := make([]*OTAUpdateAttempt, 0, otaAttemptsPerFabric)
	for range otaAttemptsPerFabric + 3 {
		clk.Advance(time.Second)
		own = append(own, s.Begin(otaRulePeer))
	}
	if other.Ended() {
		t.Error("the other requestor's attempt ended")
	}
	for i, a := range own {
		if a.Ended() != (i < 4) {
			t.Errorf("own attempt %d ended: %t", i, a.Ended())
		}
	}
}
