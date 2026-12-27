// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"net"
	"slices"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// The direct answer to a QU question beside a multicast
// (BD-Matter-MdnsQUAnsweredToSender).

// resolveQuery asks for the SRV and TXT of the fixture's name with the QU bit
// and for its PTR without: the mix an iPhone was seen to send for a new
// instance.
func resolveQuery(known ...dns.RR) *dns.Msg {
	return queryMsg([]dns.Question{
		question(dummyQName, dns.TypeSRV, true),
		question(dummyQName, dns.TypeTXT, true),
		question(dummyQName, dns.TypePTR, false),
	}, known...)
}

// TestDirectAnswerToAMixedQuery: the questions with the QU bit are answered to
// the source, without the cache-flush bit and without the PTR another question
// asked for; the multicast answers the whole query with the bits it always had.
func TestDirectAnswerToAMixedQuery(t *testing.T) {
	t.Parallel()
	r, w, _ := newServerFixture()
	setRecords(r, "foo", fooPTR(), flushed(fooSRV()), flushed(fooTXT()), flushed(fooA()))
	deliver(t, r, resolveQuery(), 1, dummySource)
	got := w.take()
	expectSent(t, got, 2)
	expectResponse(t, got[0], 1, dummySource, []dns.RR{fooSRV(), fooTXT()}, []dns.RR{fooA()})
	expectResponse(t, got[1], 1, nil, []dns.RR{flushed(fooSRV()), flushed(fooTXT()), fooPTR()}, []dns.RR{flushed(fooA())})
}

// TestDirectAnswerRightAfterAnAnnouncement: an announcement does not count as
// the recent multicast that makes the answer unicast, so an all-QU query then
// gets the multicast and the direct answer.
func TestDirectAnswerRightAfterAnAnnouncement(t *testing.T) {
	t.Parallel()
	r, w, clk := newServerFixture()
	broadcastKey(r)
	clk.Advance(118 * time.Millisecond)
	_ = w.take()
	deliver(t, r, queryMsg([]dns.Question{question(dummyQName, dns.TypeSRV, true), question(dummyQName, dns.TypeTXT, true)}), 1, dummySource)
	got := w.take()
	expectSent(t, got, 2)
	expectResponse(t, got[0], 1, dummySource, []dns.RR{fooSRV(), fooTXT()}, []dns.RR{fooA()})
	expectResponse(t, got[1], 1, nil, []dns.RR{fooSRV(), fooTXT()}, []dns.RR{fooA()})
}

// TestDirectAnswerLeavesOutKnownAnswers: what the querier lists as known is in
// neither section, and with every QU answer known there is no direct packet.
func TestDirectAnswerLeavesOutKnownAnswers(t *testing.T) {
	t.Parallel()
	r, w, _ := newServerFixture()
	deliver(t, r, resolveQuery(fooTXT(), fooA()), 1, dummySource)
	multicast, direct := splitSent(w.take())
	expectSent(t, multicast, 1)
	expectSent(t, direct, 1)
	expectResponse(t, direct[0], 1, dummySource, []dns.RR{fooSRV()}, nil)

	r, w, _ = newServerFixture()
	deliver(t, r, resolveQuery(fooSRV(), fooTXT()), 1, dummySource)
	multicast, direct = splitSent(w.take())
	expectSent(t, multicast, 1)
	expectSent(t, direct, 0)
}

// TestDirectAnswerToAnAddressQuestion: the additional records follow the QU
// questions alone, so an A question gets none though the query also asks for a
// PTR.
func TestDirectAnswerToAnAddressQuestion(t *testing.T) {
	t.Parallel()
	r, w, _ := newServerFixture()
	deliver(t, r, queryMsg([]dns.Question{question("abcd.local", dns.TypeA, true), question(dummyQName, dns.TypePTR, false)}), 1, dummySource)
	multicast, direct := splitSent(w.take())
	expectSent(t, multicast, 1)
	expectResponse(t, multicast[0], 1, nil, []dns.RR{fooA(), fooPTR()}, []dns.RR{fooSRV(), fooTXT()})
	expectSent(t, direct, 1)
	expectResponse(t, direct[0], 1, dummySource, []dns.RR{fooA()}, nil)
}

// TestDirectAnswerWhileTheMulticastIsHeld: the direct answer goes at once
// while the one-second rule defers the multicast, which then goes when it would
// have gone without it.
func TestDirectAnswerWhileTheMulticastIsHeld(t *testing.T) {
	t.Parallel()
	r, w, clk := newServerFixture()
	deliver(t, r, anyQuery(), 1, dummySource)
	expectSent(t, w.take(), 1)
	clk.Advance(500 * time.Millisecond)
	deliver(t, r, resolveQuery(), 1, clientSource)
	got := w.take()
	expectSent(t, got, 1)
	expectResponse(t, got[0], 1, clientSource, []dns.RR{fooSRV(), fooTXT()}, []dns.RR{fooA()})
	clk.Advance(499 * time.Millisecond)
	expectSent(t, w.take(), 0)
	clk.Advance(time.Millisecond)
	got = w.take()
	expectSent(t, got, 1)
	expectResponse(t, got[0], 1, nil, []dns.RR{fooSRV(), fooTXT(), fooPTR()}, []dns.RR{fooA()})
}

// TestDirectAnswersToOneSourceAreBounded: a source gets one direct answer per
// service a second, and beside it the one unicast answer in place of a
// multicast; past them the query is answered by multicast alone.
func TestDirectAnswersToOneSourceAreBounded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		query *dns.Msg
		// more is how many unicast answers the queries after the first get.
		more int
	}{
		{"mixed", resolveQuery(), 0},
		{"every question QU, never multicast before", queryMsg([]dns.Question{question(dummyQName, dns.TypeANY, true)}), 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, w, clk := newServerFixture()
			deliver(t, r, c.query, 1, dummySource)
			multicast, direct := splitSent(w.take())
			expectSent(t, multicast, 1)
			expectSent(t, direct, 1)
			for range 100 {
				deliver(t, r, c.query, 1, dummySource)
			}
			multicast, direct = splitSent(w.take())
			expectSent(t, multicast, 0)
			expectSent(t, direct, c.more)
			other := &net.UDPAddr{IP: net.ParseIP("1.2.3.5"), Port: 5353}
			deliver(t, r, c.query, 1, other)
			if n := unicastTo(w, other.IP); n != 1 {
				t.Errorf("%d direct answers to a second source, want 1", n)
			}
			clk.Advance(unicastInterval)
			_ = w.take()
			deliver(t, r, c.query, 1, dummySource)
			if n := unicastTo(w, dummySource.IP); n != 1 {
				t.Errorf("%d direct answers a second later, want 1", n)
			}
		})
	}
	t.Run("multicast alone once used up", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newServerFixture()
		// The A record's answer uses the budget and holds nothing else back.
		deliver(t, r, queryMsg([]dns.Question{question("abcd.local", dns.TypeA, true)}), 1, dummySource)
		expectSent(t, w.take(), 2)
		clk.Advance(unicastInterval - time.Millisecond)
		deliver(t, r, resolveQuery(), 1, dummySource)
		got := w.take()
		expectSent(t, got, 1)
		expectResponse(t, got[0], 1, nil, []dns.RR{fooSRV(), fooTXT(), fooPTR()}, nil)
	})
}

// TestDirectAnswerToATruncatedQuery: a truncated query is answered to its
// source once it is complete, without the known answers of its continuation.
func TestDirectAnswerToATruncatedQuery(t *testing.T) {
	t.Parallel()
	r, w, clk := newServerFixture()
	first := resolveQuery()
	first.Truncated = true
	deliver(t, r, first, 1, dummySource)
	clk.Advance(truncatedWait - time.Millisecond)
	expectSent(t, w.take(), 0)
	deliver(t, r, queryMsg(nil, fooTXT()), 1, dummySource)
	clk.Advance(truncatedWait + truncatedWaitJitter*time.Millisecond)
	multicast, direct := splitSent(w.take())
	expectSent(t, multicast, 1)
	expectSent(t, direct, 1)
	expectResponse(t, direct[0], 1, dummySource, []dns.RR{fooSRV()}, []dns.RR{fooA()})
}

// TestDirectAnswerPerService: each service's packet has its own direct answer,
// sent with it, and only where that service answers a QU question.
func TestDirectAnswerPerService(t *testing.T) {
	t.Parallel()
	r, w, clk := newServerFixture()
	const other, third = "other.local.", "third.local."
	setRecords(r, "other", srvRec(other, 1, "abcd.local"))
	setRecords(r, "third", srvRec(third, 2, "abcd.local"))
	deliver(t, r, queryMsg([]dns.Question{
		question(dummyQName, dns.TypeSRV, true),
		question(other, dns.TypeSRV, false),
		question(third, dns.TypeSRV, true),
	}), 1, dummySource)
	expectSent(t, w.take(), 2)
	clk.Advance(120 * time.Millisecond)
	clk.Advance(120 * time.Millisecond)
	multicast, direct := splitSent(w.take())
	expectSent(t, multicast, 2)
	expectSent(t, direct, 1)
	if !slices.ContainsFunc(direct[0].msg.Answer, func(rr dns.RR) bool { return rr.Header().Name == third }) {
		t.Errorf("direct answers %v, want the third service's SRV", rrStrings(direct[0].msg.Answer))
	}
}

// TestDirectAnswerLeavesTheUnicastAnswer: the copy uses nothing of the unicast
// answer matter.js's rule sends in place of a multicast. A query that rule
// answers by unicast is answered so within the second of a copy, and no
// multicast is deferred for it.
func TestDirectAnswerLeavesTheUnicastAnswer(t *testing.T) {
	t.Parallel()
	srvTXT := func() *dns.Msg {
		return queryMsg([]dns.Question{question(dummyQName, dns.TypeSRV, true), question(dummyQName, dns.TypeTXT, true)})
	}
	t.Run("the same QU query again", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newServerFixture()
		deliver(t, r, srvTXT(), 1, dummySource)
		multicast, direct := splitSent(w.take())
		expectSent(t, multicast, 1)
		expectSent(t, direct, 1)
		clk.Advance(300 * time.Millisecond)
		deliver(t, r, srvTXT(), 1, dummySource)
		got := w.take()
		expectSent(t, got, 1)
		expectResponse(t, got[0], 1, dummySource, []dns.RR{fooSRV(), fooTXT()}, []dns.RR{fooA()})
		clk.Advance(2 * time.Second)
		expectSent(t, w.take(), 0)
	})
	t.Run("a QU query after a mixed one", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newServerFixture()
		deliver(t, r, resolveQuery(), 1, dummySource)
		expectSent(t, w.take(), 2)
		clk.Advance(300 * time.Millisecond)
		deliver(t, r, queryMsg([]dns.Question{question(dummyQName, dns.TypeSRV, true)}), 1, dummySource)
		got := w.take()
		expectSent(t, got, 1)
		expectResponse(t, got[0], 1, dummySource, []dns.RR{fooSRV()}, []dns.RR{fooTXT(), fooA()})
	})
	t.Run("a second mixed query gets no second copy", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newServerFixture()
		deliver(t, r, resolveQuery(), 1, dummySource)
		expectSent(t, w.take(), 2)
		clk.Advance(300 * time.Millisecond)
		deliver(t, r, resolveQuery(), 1, dummySource)
		expectSent(t, w.take(), 0)
		clk.Advance(700 * time.Millisecond)
		multicast, direct := splitSent(w.take())
		expectSent(t, multicast, 1)
		expectSent(t, direct, 0)
	})
}

// TestDirectAnswerThenAnotherQuestion: within the second of a copy another QU
// question for the service, whose records were not multicast in an answer yet,
// gets the multicast alone. After a PTR question the first copy had what it
// asks for; after an address question, or for the PTR, it had not.
func TestDirectAnswerThenAnotherQuestion(t *testing.T) {
	t.Parallel()
	ptr, srv, a := question(dummyQName, dns.TypePTR, true), question(dummyQName, dns.TypeSRV, true), question("abcd.local", dns.TypeA, true)
	for _, c := range []struct {
		name          string
		first, second dns.Question
		asked         dns.RR
		had           bool
	}{
		{"PTR, then SRV", ptr, srv, fooSRV(), true},
		{"address, then SRV", a, srv, fooSRV(), false},
		{"SRV, then PTR", srv, ptr, fooPTR(), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, w, clk := newServerFixture()
			deliver(t, r, queryMsg([]dns.Question{c.first}), 1, dummySource)
			_, direct := splitSent(w.take())
			expectSent(t, direct, 1)
			sent := append(slices.Clone(direct[0].msg.Answer), direct[0].msg.Extra...)
			if had := slices.Contains(rrStrings(sent), rrStrings([]dns.RR{c.asked})[0]); had != c.had {
				t.Errorf("the first copy %v carries %v: %v, want %v", rrStrings(sent), c.asked, had, c.had)
			}
			clk.Advance(300 * time.Millisecond)
			deliver(t, r, queryMsg([]dns.Question{c.second}), 1, dummySource)
			multicast, direct := splitSent(w.take())
			expectSent(t, direct, 0)
			expectSent(t, multicast, 1)
			expectRRs(t, "answers", multicast[0].msg.Answer, c.asked)
		})
	}
}

// TestDirectAnswerIsSplit: a copy that outgrows one message is split like the
// multicast, and all of it goes to the source.
func TestDirectAnswerIsSplit(t *testing.T) {
	t.Parallel()
	r, w, _ := newServerFixture()
	records, _, _ := quadruples(16)
	setRecords(r, "foo", records...)
	deliver(t, r, resolveQuery(), 1, dummySource)
	multicast, direct := splitSent(w.take())
	if len(direct) < 2 || len(multicast) < 2 {
		t.Fatalf("%d direct and %d multicast packets, want at least 2 each", len(direct), len(multicast))
	}
	var srvTXT, a, sent, extra []dns.RR
	for _, rr := range records {
		switch rr.Header().Rrtype {
		case dns.TypeSRV, dns.TypeTXT:
			srvTXT = append(srvTXT, rr)
		case dns.TypeA:
			a = append(a, rr)
		}
	}
	for _, p := range direct {
		if n := p.msg.Len(); n > maxMessageSize {
			t.Errorf("a direct packet of %d bytes, want at most %d", n, maxMessageSize)
		}
		if !p.dst.IP.Equal(dummySource.IP) {
			t.Errorf("a direct packet to %v, want %v", p.dst, dummySource)
		}
		sent, extra = append(sent, p.msg.Answer...), append(extra, p.msg.Extra...)
	}
	expectStrings(t, "answers", sortedRRStrings(sent), sortedRRStrings(srvTXT))
	expectStrings(t, "additionals", sortedRRStrings(extra), sortedRRStrings(a))
}
