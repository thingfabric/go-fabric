// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

// Cases of the describe "Goodbye" of matter.js
// packages/protocol/test/mdns/MdnsServerTest.ts at 2fc8945be (:1715-3164),
// ported by meaning on the goodbye fixture (newGoodbyeFixture: "foo" with
// operational.b.c.d, "window", both announced, a second passed).
//
// The responder runs every withdrawal, registration and answer under its
// mutex, so a case that interleaves a query with a send matter.js holds in
// flight (holdSend) is ported in its sequential form: the query comes after
// the send, and the assertion is on what goes out afterwards.
//
// matter.js's MdnsServer sends no goodbye of its own at its end (#close,
// MdnsServer.ts:442-452); the responder's Close says goodbye to every
// service (Responder.Close, publishEverywhereLocked). The cases that close
// therefore assert that no record with a positive TTL leaves after Close,
// not a packet count.

import (
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// gbQ is one question of the describe's query (MdnsServerTest.ts:1837-1846).
type gbQ struct {
	name  string
	qtype uint16
	qu    bool
}

// gbQuery is the describe's query: the questions from the client on the
// test interface.
func gbQuery(t *testing.T, r *Responder, qs ...gbQ) {
	t.Helper()
	questions := make([]dns.Question, 0, len(qs))
	for _, q := range qs {
		questions = append(questions, question(q.name, q.qtype, q.qu))
	}
	deliver(t, r, queryMsg(questions), 1, clientSource)
}

func answersOf(ps []sentPacket) []dns.RR {
	var out []dns.RR
	for _, p := range ps {
		out = append(out, p.msg.Answer...)
	}
	return out
}

// warnings is the describe's warnings (MdnsServerTest.ts:1833-1835): the levels above debug.
func warnings(logs logRecorder) []slog.Level {
	logs.mu.Lock()
	defer logs.mu.Unlock()
	var out []slog.Level
	for i := range *logs.recs {
		if l := (*logs.recs)[i].Level; l > slog.LevelDebug {
			out = append(out, l)
		}
	}
	return out
}

func logCount(logs logRecorder) int {
	logs.mu.Lock()
	defer logs.mu.Unlock()
	return len(*logs.recs)
}

func withLogs(r *Responder) logRecorder {
	logs := newLogRecorder()
	r.SetLogger(slog.New(logs))
	return logs
}

func hasGoodbye(m *dns.Msg) bool {
	return slices.ContainsFunc(m.Answer, func(rr dns.RR) bool { return rr.Header().Ttl == 0 })
}

func hasPositive(m *dns.Msg) bool {
	return slices.ContainsFunc(m.Answer, func(rr dns.RR) bool { return rr.Header().Ttl > 0 })
}

// withdrawnServices is the describe's withdrawnServices: the names of the
// SRV goodbyes.
func withdrawnServices(ps []sentPacket) []string {
	var out []string
	for _, rr := range goodbyesIn(ps) {
		if rr.Header().Rrtype == dns.TypeSRV {
			out = append(out, rr.Header().Name)
		}
	}
	slices.Sort(out)
	return out
}

func TestMdnsServerGoodbyeAnswersAroundWithdrawal(t *testing.T) {
	t.Parallel()
	opSRV := gbQ{name: gbOperational, qtype: dns.TypeSRV}
	winSRV := gbQ{name: gbWindow, qtype: dns.TypeSRV}

	t.Run("answers queries that arrive during the goodbye only for the remaining services", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		withdrawKey(r, "window")
		if gb := w.take(); len(gb) != 1 || !hasGoodbye(gb[0].msg) {
			t.Fatalf("%d packets for the withdrawal, want the one goodbye", len(gb))
		}
		gbQuery(t, r, winSRV)
		gbQuery(t, r, gbQ{name: gbHost, qtype: dns.TypeA})
		clk.Advance(2 * time.Second)
		expectStrings(t, "answers", summarize(answersOf(w.take())), []string{"A " + gbHost + " ttl=120"})
	})
	t.Run("drops an answer for a service withdrawn while the answer waits", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, opSRV, winSRV)
		expectStrings(t, "first packet", summarize(answersOf(w.take())), []string{"SRV " + gbOperational + " ttl=120"})
		withdrawKey(r, "window")
		w.take()
		clk.Advance(2 * time.Second)
		expectSent(t, w.take(), 0)
	})
	t.Run("drops an answer for a service registered again while the answer waits", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, opSRV, winSRV)
		expectStrings(t, "first packet", summarize(answersOf(w.take())), []string{"SRV " + gbOperational + " ttl=120"})
		withdrawKey(r, "window")
		setGen(r, "window", func() []dns.RR { return gbServiceRecords(gbNextWindow, recordTTL) })
		w.take()
		clk.Advance(2 * time.Second)
		expectSent(t, w.take(), 0)
	})
	t.Run("leaves a service withdrawn while the announcement waits out of the announcement", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, opSRV)
		w.take()
		// The announcement is pending (a timer of no delay), the
		// withdrawal comes before it goes out.
		r.mu.Lock()
		r.announceLocked(nil, true)
		r.mu.Unlock()
		withdrawKey(r, "window")
		clk.Advance(0)
		got := w.take()
		for _, p := range got {
			for _, rr := range p.msg.Answer {
				if rr.Header().Name == gbWindow && rr.Header().Ttl > 0 {
					t.Errorf("window announced after its withdrawal: %v", rr)
				}
			}
		}
		expectStrings(t, "withdrawn services", withdrawnServices(got), []string{gbWindow})
	})
	t.Run("keeps a service registered again under the same name while the goodbye runs", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newGoodbyeFixture(t)
		withdrawKey(r, "window")
		setGen(r, "window", func() []dns.RR { return gbServiceRecords(gbNextWindow, recordTTL) })
		expectStrings(t, "withdrawn services", withdrawnServices(w.take()), []string{gbWindow})
		gbQuery(t, r, gbQ{name: gbNextWindow, qtype: dns.TypeSRV})
		expectStrings(t, "answers", summarize(answersOf(w.take())), []string{"SRV " + gbNextWindow + " ttl=120"})
	})
	t.Run("answers for the remaining service a query that arrives while the goodbye is sent", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		withdrawKey(r, "foo")
		gbQuery(t, r, gbQ{name: gbHost, qtype: dns.TypeA}, opSRV)
		clk.Advance(2 * time.Second)
		var answers []dns.RR
		for _, p := range w.take() {
			if !hasGoodbye(p.msg) {
				answers = append(answers, p.msg.Answer...)
			}
		}
		expectStrings(t, "answers", summarize(answers), []string{"A " + gbHost + " ttl=120"})
	})
	t.Run("sends the goodbye after an answer in flight and leaves out what was registered meanwhile", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newGoodbyeFixture(t)
		withdrawKey(r, "foo")
		w.take()
		gbQuery(t, r, winSRV)
		setGen(r, "next", func() []dns.RR { return gbServiceRecords(gbNextWindow, recordTTL) })
		withdrawKey(r, "window")
		got := w.take()
		per := make([][]string, 0, len(got))
		for _, p := range got {
			per = append(per, summarize(p.msg.Answer))
		}
		want := [][]string{
			{"SRV " + gbWindow + " ttl=120"},
			{"PTR " + gbDummy + " ttl=0", "SRV " + gbWindow + " ttl=0"},
		}
		// Sequential form: "next" is registered before the withdrawal
		// runs; the goodbye leaves out the host address it keeps, and
		// its registration announces nothing.
		if !slices.EqualFunc(per, want, slices.Equal[[]string]) {
			t.Fatalf("sent %v, want %v", per, want)
		}
	})
	t.Run("multicasts a record once for overlapping queries", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, opSRV, winSRV)
		gbQuery(t, r, winSRV)
		clk.Advance(2 * time.Second)
		n := 0
		for _, rr := range answersOf(w.take()) {
			if rr.Header().Name == gbWindow && rr.Header().Rrtype == dns.TypeSRV {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("window SRV multicast %d times, want 1", n)
		}
	})
	t.Run("answers a pointer query with the pointer of every service of the type", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, gbQ{name: gbDummy, qtype: dns.TypePTR})
		clk.Advance(200 * time.Millisecond)
		var targets []string
		for _, rr := range answersOf(w.take()) {
			if p, ok := rr.(*dns.PTR); ok {
				targets = append(targets, p.Ptr)
			}
		}
		expectStrings(t, "pointer targets", targets, []string{gbOperational, gbWindow})
	})
	t.Run("answers a repeated question at 950 ms once the second has passed", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		answeredAt := clk.Now()
		gbQuery(t, r, gbQ{name: gbDummy, qtype: dns.TypePTR})
		for n := 0; n < 2; {
			clk.Advance(time.Millisecond)
			n += len(w.take())
		}
		setGen(r, "late", func() []dns.RR { return []dns.RR{ptrRR(gbDummy, "late.b.c.d.")} })
		clk.Advance(950*time.Millisecond - clk.Now().Sub(answeredAt))
		gbQuery(t, r, gbQ{name: gbDummy, qtype: dns.TypePTR})
		ptrs := func(ps []sentPacket) []string {
			var out []string
			for _, rr := range answersOf(ps) {
				if p, ok := rr.(*dns.PTR); ok {
					out = append(out, p.Ptr)
				}
			}
			return out
		}
		expectStrings(t, "immediate", ptrs(w.take()), []string{"late.b.c.d."})
		clk.Advance(2 * time.Second)
		expectStrings(t, "after the second", ptrs(w.take()), []string{gbOperational, gbWindow})
	})
	t.Run("sends no answer chunk of a withdrawn service after its goodbye", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		const big = "big.b.c.d."
		setGen(r, "big", func() []dns.RR {
			rrs := make([]dns.RR, 0, 13)
			rrs = append(rrs, srvRec(big, 1234, gbHost))
			for i := range 12 {
				rrs = append(rrs, txtRR(big, "K"+string(rune('a'+i))+"="+strings.Repeat("x", 200)))
			}
			return rrs
		})
		broadcastKey(r, "big")
		clk.Advance(time.Second)
		w.take()
		gbQuery(t, r, gbQ{name: big, qtype: dns.TypeANY})
		withdrawKey(r, "big")
		got := w.take()
		goodbye, last, chunks := -1, -1, 0
		for i, p := range got {
			if goodbye < 0 && hasGoodbye(p.msg) {
				goodbye = i
			}
			if slices.ContainsFunc(p.msg.Answer, func(rr dns.RR) bool { return rr.Header().Name == big && rr.Header().Ttl > 0 }) {
				last = i
				chunks++
			}
		}
		if chunks < 2 {
			t.Fatalf("%d answer chunks, want more than one", chunks)
		}
		if goodbye <= last {
			t.Fatalf("goodbye at packet %d, answer chunk at %d", goodbye, last)
		}
	})
	t.Run("multicasts a record again to a QU query after its goodbye and registration again", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, winSRV)
		w.take()
		clk.Advance(time.Second)
		withdrawKey(r, "window")
		setGen(r, "window", func() []dns.RR { return gbServiceRecords(gbWindow, recordTTL) })
		w.take()
		gbQuery(t, r, gbQ{name: gbWindow, qtype: dns.TypeSRV, qu: true})
		clk.Advance(time.Second)
		// matter.js sends the multicast alone; the direct copy is this
		// module's (BD-Matter-MdnsQUAnsweredToSender).
		multicast, direct := splitSent(w.take())
		expectStrings(t, "answers", summarize(answersOf(multicast)), []string{"SRV " + gbWindow + " ttl=120"})
		expectSent(t, direct, 1)
		expectStrings(t, "direct answers", summarize(answersOf(direct)), []string{"SRV " + gbWindow + " ttl=120"})
	})
	t.Run("does not multicast an unchanged record again within a second of a refresh", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, gbQ{name: gbHost, qtype: dns.TypeA})
		refresh(r)
		gbQuery(t, r, gbQ{name: gbHost, qtype: dns.TypeANY})
		clk.Advance(500 * time.Millisecond)
		if n := len(hostRecords(answersOf(w.take()))); n != 1 {
			t.Fatalf("host address multicast %d times, want 1", n)
		}
	})
	t.Run("publishes only the masked records after a refresh", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		masked := false
		const vendor = "_V1._sub._matterc._udp.local."
		setGen(r, "masked", func() []dns.RR {
			var rrs []dns.RR
			if !masked {
				rrs = append(rrs, ptrRR(vendor, "masked.b.c.d."))
			}
			return append(rrs, srvRec("masked.b.c.d.", 1234, gbHost))
		})
		masked = true
		refresh(r)
		gbQuery(t, r, gbQ{name: vendor, qtype: dns.TypePTR})
		clk.Advance(2 * time.Second)
		broadcastKey(r, "masked")
		for _, rr := range answersOf(w.take()) {
			if strings.HasPrefix(rr.Header().Name, "_V1") {
				t.Errorf("masked record published: %v", rr)
			}
		}
	})
}

func hostRecords(rrs []dns.RR) []dns.RR {
	return slices.DeleteFunc(slices.Clone(rrs), func(rr dns.RR) bool {
		return !strings.EqualFold(rr.Header().Name, gbHost) || rr.Header().Rrtype != dns.TypeA
	})
}

func TestMdnsServerGoodbyeSendFailures(t *testing.T) {
	t.Parallel()
	goodbyes := func(m *dns.Msg) Reach {
		if hasGoodbye(m) {
			return ReachFailed
		}
		return ReachAll
	}
	t.Run("notices failed goodbyes once per outage of the interface", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		logs := withLogs(r)
		w.setFail(goodbyes)
		withdrawKey(r, "window")
		broadcastKey(r)
		if n := len(warnings(logs)); n != 1 {
			t.Fatalf("%d warnings after the failed goodbye, want 1", n)
		}
		w.setFail(nil)
		broadcastKey(r)
		if len(goodbyesIn(w.take())) == 0 {
			t.Fatal("no goodbye once the interface sends again")
		}
		w.setFail(goodbyes)
		setGen(r, "window", func() []dns.RR { return gbServiceRecords(gbWindow, recordTTL) })
		broadcastKey(r, "window")
		clk.Advance(2 * time.Second)
		if !slices.Contains(summarize(answersOf(w.take())), "SRV "+gbWindow+" ttl=120") {
			t.Fatal("window not announced again")
		}
		withdrawKey(r, "window")
		if n := len(warnings(logs)); n != 2 {
			t.Fatalf("%d warnings, want one per outage (2)", n)
		}
	})
	t.Run("logs a goodbye that fails while the server closes at debug level", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newGoodbyeFixture(t)
		logs := withLogs(r)
		var attempted atomic.Bool
		w.setFail(func(m *dns.Msg) Reach {
			if hasGoodbye(m) {
				attempted.Store(true)
				return ReachFailed
			}
			return ReachAll
		})
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		if !attempted.Load() {
			t.Fatal("Close sent no goodbye")
		}
		if logCount(logs) == 0 {
			t.Fatal("the failed goodbye logged nothing")
		}
		if n := warnings(logs); len(n) != 0 {
			t.Fatalf("levels above debug %v while closing, want none", n)
		}
	})
	t.Run("sends the next packet of an answer after a failed multicast send and notices the outage once", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		logs := withLogs(r)
		w.setFail(func(m *dns.Msg) Reach {
			if hasPositive(m) {
				return ReachFailed
			}
			return ReachAll
		})
		for range 2 {
			gbQuery(t, r, gbQ{name: gbOperational, qtype: dns.TypeSRV})
			clk.Advance(2 * time.Second)
		}
		w.setFail(func(m *dns.Msg) Reach {
			if slices.ContainsFunc(m.Answer, func(rr dns.RR) bool { return rr.Header().Name == gbOperational }) {
				return ReachFailed
			}
			return ReachAll
		})
		gbQuery(t, r, gbQ{name: gbOperational, qtype: dns.TypeSRV}, gbQ{name: gbWindow, qtype: dns.TypeSRV})
		clk.Advance(200 * time.Millisecond)
		expectStrings(t, "answers", summarize(answersOf(w.take())), []string{"SRV " + gbWindow + " ttl=120"})
		if n := len(warnings(logs)); n != 1 {
			t.Fatalf("%d warnings, want 1", n)
		}
	})
	t.Run("logs a failed unicast answer at debug level", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		logs := withLogs(r)
		gbQuery(t, r, gbQ{name: gbWindow, qtype: dns.TypeSRV})
		w.take()
		clk.Advance(time.Second)
		failAll := func(*dns.Msg) Reach { return ReachFailed }
		w.mu.Lock()
		w.failUnicast = failAll
		w.mu.Unlock()
		w.setFail(failAll)
		gbQuery(t, r, gbQ{name: gbWindow, qtype: dns.TypeSRV, qu: true})
		clk.Advance(10 * time.Millisecond)
		if logCount(logs) == 0 {
			t.Fatal("the failed unicast answer logged nothing")
		}
		if n := len(warnings(logs)); n != 0 {
			t.Fatalf("%d warnings for a failed unicast answer, want 0", n)
		}
		clk.Advance(time.Second)
		gbQuery(t, r, gbQ{name: gbWindow, qtype: dns.TypeSRV})
		clk.Advance(200 * time.Millisecond)
		if n := len(warnings(logs)); n != 1 {
			t.Fatalf("%d warnings after the failed multicast, want 1", n)
		}
	})
	t.Run("skips the remaining announcements after a failed send and notices the outage", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newGoodbyeFixture(t)
		logs := withLogs(r)
		w.setFail(func(m *dns.Msg) Reach {
			if slices.ContainsFunc(m.Answer, func(rr dns.RR) bool { return rr.Header().Name == gbOperational }) {
				return ReachFailed
			}
			return ReachAll
		})
		broadcastKey(r)
		expectSent(t, w.take(), 0)
		if n := len(warnings(logs)); n != 1 {
			t.Fatalf("%d warnings, want 1", n)
		}
	})
	t.Run("answers again at once after a multicast whose send failed", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		withLogs(r)
		w.setFail(func(*dns.Msg) Reach { return ReachFailed })
		gbQuery(t, r, gbQ{name: gbWindow, qtype: dns.TypeSRV})
		clk.Advance(100 * time.Millisecond)
		w.setFail(nil)
		gbQuery(t, r, gbQ{name: gbWindow, qtype: dns.TypeSRV})
		clk.Advance(100 * time.Millisecond)
		expectStrings(t, "answers", summarize(answersOf(w.take())), []string{"SRV " + gbWindow + " ttl=120"})
	})
}

func TestMdnsServerGoodbyeClose(t *testing.T) {
	t.Parallel()
	noPositiveAfter := func(t *testing.T, ps []sentPacket) {
		t.Helper()
		for _, p := range ps {
			if hasPositive(p.msg) {
				t.Errorf("a record with a positive TTL after close: %v", summarize(p.msg.Answer))
			}
		}
	}
	t.Run("stops an answer that waits between packets when the server closes", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		logs := withLogs(r)
		gbQuery(t, r, gbQ{name: gbOperational, qtype: dns.TypeSRV}, gbQ{name: gbWindow, qtype: dns.TypeSRV})
		expectSent(t, w.take(), 1)
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		clk.Advance(2 * time.Second)
		noPositiveAfter(t, w.take())
		if n := len(warnings(logs)); n != 0 {
			t.Fatalf("%d warnings, want 0", n)
		}
	})
	t.Run("sends only goodbyes when the server closes while an announcement waits behind a send", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, gbQ{name: gbOperational, qtype: dns.TypeSRV})
		w.take()
		r.mu.Lock()
		r.announceLocked(nil, true)
		r.mu.Unlock()
		withdrawKey(r, "window")
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		clk.Advance(2 * time.Second)
		got := w.take()
		noPositiveAfter(t, got)
		if !slices.Contains(withdrawnServices(got), gbWindow) {
			t.Fatalf("no goodbye for window: %v", withdrawnServices(got))
		}
	})
	t.Run("drops the deferred answer on close without waiting for it", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, gbQ{name: gbWindow, qtype: dns.TypeSRV})
		w.take()
		clk.Advance(500 * time.Millisecond)
		gbQuery(t, r, gbQ{name: gbWindow, qtype: dns.TypeSRV})
		clk.Advance(10 * time.Millisecond)
		now := clk.Now()
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		if !clk.Now().Equal(now) {
			t.Fatal("close waited")
		}
		clk.Advance(2 * time.Second)
		noPositiveAfter(t, w.take())
	})
}
