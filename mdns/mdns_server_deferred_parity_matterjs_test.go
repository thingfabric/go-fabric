// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

// The deferred answer, known-answer suppression and closing cases of the
// describe "Goodbye" of matter.js packages/protocol/test/mdns/
// MdnsServerTest.ts at 2fc8945be (MdnsServerTest.ts:2433-3163), and the
// "Close" case of a truncated query (MdnsServerTest.ts:3214-3235), ported by
// meaning on the goodbye fixture (see mdns_server_goodbye_parity_matterjs_test.go).
// Two deferral cases of that range have no port: "varies the delay between
// the packets of one answer" (MdnsServerTest.ts:2762) and "sends a deferred
// additional record alone in the answer section" (MdnsServerTest.ts:2987).

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// addressTypes renders each packet's address record types, sorted.
func addressTypes(p sentPacket) string {
	var ts []string
	for _, rr := range append(slices.Clone(p.msg.Answer), p.msg.Extra...) {
		if t := rr.Header().Rrtype; t == dns.TypeA || t == dns.TypeAAAA {
			ts = append(ts, dns.TypeToString[t])
		}
	}
	slices.Sort(ts)
	return strings.Join(ts, " ")
}

// sections renders a packet's answers and additional records as the
// test's [summarize(answers), summarize(additionalRecords)].
func sections(ps []sentPacket) [][2][]string {
	out := make([][2][]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, [2][]string{summarize(p.msg.Answer), summarize(p.msg.Extra)})
	}
	return out
}

func expectSections(t *testing.T, got []sentPacket, want ...[2][]string) {
	t.Helper()
	g := sections(got)
	eq := len(g) == len(want)
	for i := 0; eq && i < len(g); i++ {
		eq = slices.Equal(g[i][0], want[i][0]) && slices.Equal(g[i][1], want[i][1])
	}
	if !eq {
		t.Fatalf("sent %v, want %v", g, want)
	}
}

func sec(answers []string, additional ...string) [2][]string {
	if additional == nil {
		additional = []string{}
	}
	if answers == nil {
		answers = []string{}
	}
	return [2][]string{answers, additional}
}

func TestMdnsServerGoodbyeDeferredAnswer(t *testing.T) {
	t.Parallel()
	winSRV := gbQ{name: gbWindow, qtype: dns.TypeSRV}
	opSRV := gbQ{name: gbOperational, qtype: dns.TypeSRV}
	hostA := gbQ{name: gbHost, qtype: dns.TypeA}
	srv120 := func(name string) []string { return []string{"SRV " + name + " ttl=120"} }
	a120 := "A " + gbHost + " ttl=120"

	t.Run("answers a question after a goodbye and registration again once the second after the goodbye passed", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, winSRV)
		w.take()
		clk.Advance(time.Second)
		withdrawKey(r, "window")
		goodbyeAt := clk.Now()
		setGen(r, "window", func() []dns.RR { return gbServiceRecords(gbWindow, recordTTL) })
		w.take()
		gbQuery(t, r, winSRV)
		var got []sentPacket
		for len(got) == 0 && clk.Now().Sub(goodbyeAt) < 3*time.Second {
			clk.Advance(10 * time.Millisecond)
			got = w.take()
		}
		if d := clk.Now().Sub(goodbyeAt); d < 900*time.Millisecond {
			t.Fatalf("answered %v after the goodbye, want at least 900ms", d)
		}
		expectStrings(t, "answers", summarize(answersOf(got)), srv120(gbWindow))
	})
	t.Run("sends only the held record in the deferred answer", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, winSRV)
		w.take()
		clk.Advance(100 * time.Millisecond)
		gbQuery(t, r, winSRV, opSRV)
		clk.Advance(2 * time.Second)
		expectSections(t, w.take(), sec(srv120(gbOperational), a120), sec(srv120(gbWindow), a120))
	})
	t.Run("sends no additional records with a deferred answer to an address query", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, hostA)
		clk.Advance(500 * time.Millisecond)
		gbQuery(t, r, hostA)
		clk.Advance(2 * time.Second)
		got := w.take()
		expectSent(t, got, 2)
		expectSections(t, got[1:], sec([]string{a120}))
	})
	t.Run("sends no deferred packet for a record withdrawn before it was due", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, winSRV)
		clk.Advance(500 * time.Millisecond)
		gbQuery(t, r, winSRV)
		clk.Advance(10 * time.Millisecond)
		withdrawKey(r, "window")
		clk.Advance(2 * time.Second)
		got := w.take()
		allGoodbye := make([]bool, 0, len(got))
		for _, p := range got {
			allGoodbye = append(allGoodbye, !hasPositive(p.msg))
		}
		if !slices.Equal(allGoodbye, []bool{false, true}) {
			t.Fatalf("packets (all TTL 0) %v, want [false true]", allGoodbye)
		}
	})
	t.Run("announces a record registered again at once after its goodbye", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		withdrawKey(r, "window")
		goodbyeAt := clk.Now()
		setGen(r, "window", func() []dns.RR { return gbServiceRecords(gbWindow, recordTTL) })
		w.take()
		broadcastKey(r, "window")
		s := &stampWire{w: w, clk: clk}
		s.waitFor(2 * time.Second)
		for _, p := range s.sent {
			if slices.ContainsFunc(p.msg.Answer, func(rr dns.RR) bool {
				return rr.Header().Name == gbWindow && rr.Header().Rrtype == dns.TypeSRV && rr.Header().Ttl > 0
			}) {
				if d := p.at.Sub(goodbyeAt); d >= 100*time.Millisecond {
					t.Fatalf("announced %v after the goodbye, want below 100ms", d)
				}
				return
			}
		}
		t.Fatal("window SRV not announced")
	})
	t.Run("multicasts the reply to a query that mixes QU and QM questions", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, winSRV)
		w.take()
		clk.Advance(time.Second)
		gbQuery(t, r, gbQ{name: gbWindow, qtype: dns.TypeSRV, qu: true}, gbQ{name: gbWindow, qtype: dns.TypePTR})
		clk.Advance(200 * time.Millisecond)
		// matter.js sends the multicast alone; here the client gets the SRV
		// it asked for with the QU bit as well
		// (BD-Matter-MdnsQUAnsweredToSender).
		multicast, direct := splitSent(w.take())
		expectSent(t, multicast, 1)
		expectSent(t, direct, 1)
		if !direct[0].dst.IP.Equal(clientSource.IP) {
			t.Errorf("direct answer to %v, want %v", direct[0].dst, clientSource)
		}
		expectStrings(t, "direct answers", summarize(direct[0].msg.Answer), []string{"SRV " + gbWindow + " ttl=120"})
	})
	t.Run("notices a failing deferred send once per outage", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		logs := withLogs(r)
		failAll := func(*dns.Msg) Reach { return ReachFailed }
		gbQuery(t, r, winSRV)
		w.setFail(failAll)
		for range 2 {
			for range 2 {
				clk.Advance(500 * time.Millisecond)
				gbQuery(t, r, winSRV)
				clk.Advance(time.Second)
			}
			w.setFail(nil)
			gbQuery(t, r, opSRV)
			clk.Advance(time.Second)
			w.setFail(failAll)
		}
		if n := len(warnings(logs)); n != 2 {
			t.Fatalf("%d warnings, want 2", n)
		}
	})
	t.Run("does not send a deferred record before its second has passed when the timer fires early", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		s := &stampWire{w: w, clk: clk}
		gbQuery(t, r, winSRV)
		s.waitFor(500 * time.Millisecond)
		gbQuery(t, r, winSRV)
		// The deferred timer fires 50 ms early: its callback, run by hand.
		s.waitFor(450 * time.Millisecond)
		r.mu.Lock()
		r.sendDeferredLocked(1, r.linkStates[1])
		r.mu.Unlock()
		s.waitFor(2 * time.Second)
		if len(s.sent) != 2 {
			t.Fatalf("%d packets, want 2", len(s.sent))
		}
		if d := s.sent[1].at.Sub(s.sent[0].at); d < time.Second {
			t.Fatalf("deferred answer %v after the first, want at least 1s", d)
		}
	})
	t.Run("sends each deferred record once its own second has passed", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		s := &stampWire{w: w, clk: clk}
		gbQuery(t, r, winSRV)
		s.waitFor(300 * time.Millisecond)
		gbQuery(t, r, opSRV)
		s.waitFor(200 * time.Millisecond)
		gbQuery(t, r, winSRV, opSRV)
		s.waitFor(2 * time.Second)
		per := make([][]string, 0, len(s.sent))
		for _, p := range s.sent {
			per = append(per, summarize(p.msg.Answer))
		}
		want := [][]string{srv120(gbWindow), srv120(gbOperational), srv120(gbWindow), srv120(gbOperational)}
		if !slices.EqualFunc(per, want, slices.Equal[[]string]) {
			t.Fatalf("answers %v, want %v", per, want)
		}
		for _, pair := range [][2]int{{0, 2}, {1, 3}} {
			d := s.sent[pair[1]].at.Sub(s.sent[pair[0]].at)
			if d < time.Second || d > time.Second+5*time.Millisecond {
				t.Errorf("packet %d %v after packet %d, want 1s to 1s+5ms", pair[1], d, pair[0])
			}
		}
	})
	t.Run("sends one deferred answer for many queries that hit the same held record", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, winSRV)
		clk.Advance(500 * time.Millisecond)
		for range 5 {
			gbQuery(t, r, winSRV)
		}
		clk.Advance(2 * time.Second)
		expectSent(t, w.take(), 2)
	})
	t.Run("waits 20 to 120 ms between the packets of one answer", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		s := &stampWire{w: w, clk: clk}
		gbQuery(t, r, opSRV, winSRV)
		for range 200 {
			s.waitFor(time.Millisecond)
		}
		if len(s.sent) != 2 {
			t.Fatalf("%d packets, want 2", len(s.sent))
		}
		if d := s.sent[1].at.Sub(s.sent[0].at); d < 20*time.Millisecond || d > 121*time.Millisecond {
			t.Fatalf("gap %v, want 20ms to 121ms", d)
		}
	})
	t.Run("does not send a deferred record that another packet carried after its second passed", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		firstAt := clk.Now()
		gbQuery(t, r, winSRV)
		clk.Advance(500 * time.Millisecond)
		gbQuery(t, r, winSRV)
		clk.Advance(980*time.Millisecond - clk.Now().Sub(firstAt))
		// matter.js holds the deferred send behind a send in flight, so
		// a window query answered after the second passed comes first.
		// The responder has no send gate: the deferred timer is stopped
		// here and its callback run by hand after that answer.
		r.mu.Lock()
		st := r.linkStates[1]
		st.deferredTimer.Stop()
		r.mu.Unlock()
		gbQuery(t, r, opSRV)
		clk.Advance(40 * time.Millisecond)
		gbQuery(t, r, winSRV)
		r.mu.Lock()
		r.sendDeferredLocked(1, st)
		r.mu.Unlock()
		clk.Advance(3 * time.Second)
		n := 0
		for _, rr := range answersOf(w.take()) {
			if rr.Header().Name == gbWindow && rr.Header().Rrtype == dns.TypeSRV {
				n++
			}
		}
		if n != 2 {
			t.Fatalf("window SRV sent %d times, want 2", n)
		}
	})
	t.Run("sends the additional record of a deferred answer that was never multicast", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		setGen(r, "fresh", func() []dns.RR {
			return []dns.RR{srvRec("fresh.b.c.d.", 1, "fresh.local."), addrRR("fresh.local.", "10.4.4.4")}
		})
		deliver(t, r, queryMsg([]dns.Question{question("fresh.b.c.d.", dns.TypeSRV, false)}, addrRR("fresh.local.", "10.4.4.4")), 1, clientSource)
		clk.Advance(500 * time.Millisecond)
		gbQuery(t, r, gbQ{name: "fresh.b.c.d.", qtype: dns.TypeSRV})
		clk.Advance(time.Second)
		expectSections(t, w.take(), sec(srv120("fresh.b.c.d.")), sec(srv120("fresh.b.c.d."), "A fresh.local. ttl=120"))
	})
	t.Run("sends a record deferred as answer and as additional record in the answer section", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, hostA)
		w.take()
		clk.Advance(100 * time.Millisecond)
		gbQuery(t, r, opSRV)
		clk.Advance(100 * time.Millisecond)
		gbQuery(t, r, hostA)
		clk.Advance(time.Second)
		expectSections(t, w.take(), sec(srv120(gbOperational)), sec([]string{a120}))
	})
	t.Run("holds the address records of one name together", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		setGen(r, "ds", func() []dns.RR {
			return []dns.RR{flushed(addrRR("ds.local.", "10.5.5.5")), flushed(addrRR("ds.local.", "fd00::5"))}
		})
		deliver(t, r, queryMsg([]dns.Question{question("ds.local.", dns.TypeANY, false)}, addrRR("ds.local.", "10.5.5.5")), 1, clientSource)
		clk.Advance(500 * time.Millisecond)
		gbQuery(t, r, gbQ{name: "ds.local.", qtype: dns.TypeANY})
		clk.Advance(300 * time.Millisecond)
		got := w.take()
		expectSent(t, got, 1)
		clk.Advance(time.Second)
		got = append(got, w.take()...)
		types := make([]string, 0, len(got))
		for _, p := range got {
			ts := make([]string, 0, len(p.msg.Answer))
			for _, rr := range p.msg.Answer {
				ts = append(ts, dns.TypeToString[rr.Header().Rrtype])
			}
			types = append(types, strings.Join(ts, " "))
		}
		expectStrings(t, "answer types", types, []string{"AAAA", "A AAAA"})
	})
	t.Run("holds the address records of one name together across answers and additional records", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		setGen(r, "ds", func() []dns.RR {
			return []dns.RR{srvRec("ds.b.c.d.", 1, "ds.local."), flushed(addrRR("ds.local.", "10.5.5.5")), flushed(addrRR("ds.local.", "fd00::5"))}
		})
		gbQuery(t, r, gbQ{name: "ds.local.", qtype: dns.TypeAAAA})
		w.take()
		clk.Advance(500 * time.Millisecond)
		gbQuery(t, r, gbQ{name: "ds.local.", qtype: dns.TypeA}, gbQ{name: "ds.b.c.d.", qtype: dns.TypeSRV})
		clk.Advance(1500 * time.Millisecond)
		got := w.take()
		per := make([]string, 0, len(got))
		for _, p := range got {
			per = append(per, addressTypes(p))
		}
		expectStrings(t, "addresses per packet", per, []string{"", "A AAAA"})
	})
	t.Run("carries a record asked for twice in one query once and clears the bit of its incomplete set", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newGoodbyeFixture(t)
		setGen(r, "dual", func() []dns.RR {
			return []dns.RR{flushed(srvRec("dual.b.c.d.", 1, gbHost)), flushed(srvRec("dual.b.c.d.", 2, gbHost))}
		})
		deliver(t, r, queryMsg([]dns.Question{question("dual.b.c.d.", dns.TypeANY, false), question("dual.b.c.d.", dns.TypeSRV, false)},
			srvRec("dual.b.c.d.", 2, gbHost)), 1, clientSource)
		got := w.take()
		if len(got) == 0 {
			t.Fatal("no answer")
		}
		var ans []string
		for _, rr := range got[0].msg.Answer {
			s, _ := rr.(*dns.SRV)
			flush := "false"
			if rr.Header().Class&classCacheFlush != 0 {
				flush = "true"
			}
			if s != nil {
				ans = append(ans, string(rune('0'+s.Port))+" "+flush)
			}
		}
		expectStrings(t, "answers", ans, []string{"1 false"})
	})
	t.Run("keeps additional records of a unicast reply that multicast would hold back", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		gbQuery(t, r, winSRV)
		w.take()
		clk.Advance(500 * time.Millisecond)
		gbQuery(t, r, gbQ{name: gbWindow, qtype: dns.TypeSRV, qu: true})
		got := w.take()
		expectSent(t, got, 1)
		if got[0].dst == nil || !got[0].dst.IP.Equal(clientSource.IP) {
			t.Fatalf("sent to %v, want unicast to the client", got[0].dst)
		}
		expectStrings(t, "additional", summarize(got[0].msg.Extra), []string{a120})
	})
	t.Run("answers a query for a name registered after the names were claimed", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newGoodbyeFixture(t)
		setGen(r, "other", func() []dns.RR { return []dns.RR{srvRec("other.service.local.", 1234, gbHost)} })
		gbQuery(t, r, gbQ{name: "other.service.local.", qtype: dns.TypeSRV})
		expectStrings(t, "answers", summarize(answersOf(w.take())), srv120("other.service.local."))
	})
	t.Run("announces two services registered at the same time", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newGoodbyeFixture(t)
		setGen(r, "a", func() []dns.RR { return []dns.RR{srvRec("a.b.c.d.", 1, gbHost)} })
		setGen(r, "b", func() []dns.RR { return []dns.RR{srvRec("b.b.c.d.", 2, gbHost)} })
		broadcastKey(r, "a", "b")
		expectStrings(t, "answers", summarize(answersOf(w.take())), []string{"SRV a.b.c.d. ttl=120", "SRV b.b.c.d. ttl=120"})
	})
}

func TestMdnsServerGoodbyeKnownAnswers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(r *Responder)
		query *dns.Msg
	}{
		{
			name: "suppresses a known answer that writes the same IPv6 address another way",
			setup: func(r *Responder) {
				setGen(r, "v6", func() []dns.RR { return []dns.RR{addrRR("v6.local.", "abcd:0:0::1")} })
			},
			query: queryMsg([]dns.Question{question("v6.local.", dns.TypeAAAA, false)}, addrRR("v6.local.", "abcd::1")),
		},
		{
			name: "suppresses a known answer whose pointer target differs in case",
			query: queryMsg([]dns.Question{question(gbDummy, dns.TypePTR, false)},
				ptrRR(gbDummy, "OPERATIONAL.b.c.d."), ptrRR(gbDummy, "WINDOW.B.C.D.")),
		},
		{
			name:  "suppresses a known answer whose SRV target differs in case",
			query: queryMsg([]dns.Question{question(gbWindow, dns.TypeSRV, false)}, srvRec(gbWindow, 1234, "ABCD.LOCAL.")),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, w, clk := newGoodbyeFixture(t)
			if c.setup != nil {
				c.setup(r)
			}
			deliver(t, r, c.query, 1, clientSource)
			clk.Advance(2 * time.Second)
			expectSent(t, w.take(), 0)
		})
	}
}

func TestMdnsServerGoodbyeRegistrationAndClose(t *testing.T) {
	t.Parallel()
	// "returns an inert registration ${when}": Go's Publish has no
	// registration handle; after Close it refuses with an error and keeps
	// nothing, and Withdraw finds nothing to withdraw — nothing is sent
	// and nothing is logged.
	for _, when := range []string{"after close", "while close starts"} {
		t.Run("returns an inert registration "+when, func(t *testing.T) {
			t.Parallel()
			r, w, _ := newGoodbyeFixture(t)
			svc := operationalFixture(port1)
			if when == "after close" {
				if err := r.Close(); err != nil {
					t.Fatal(err)
				}
				if err := r.Publish(context.Background(), svc, EventStartup); err == nil {
					t.Fatal("Publish after Close succeeded")
				}
			} else {
				if err := r.Publish(context.Background(), svc, EventStartup); err != nil {
					t.Fatal(err)
				}
				if err := r.Close(); err != nil {
					t.Fatal(err)
				}
			}
			w.take()
			logs := withLogs(r)
			if err := r.Withdraw(context.Background(), svc.InstanceName, svc.ServiceType); !errors.Is(err, ErrServiceNotFound) {
				t.Fatalf("Withdraw: %v, want ErrServiceNotFound", err)
			}
			expectSent(t, w.take(), 0)
			if n := logCount(logs); n != 0 {
				t.Fatalf("%d log lines for the withdrawal, want 0", n)
			}
		})
	}
	t.Run("keeps nothing registered when the server closes while a registration runs", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newGoodbyeFixture(t)
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		w.take()
		logs := withLogs(r)
		if err := r.Publish(context.Background(), operationalFixture(port1), EventStartup); err == nil {
			t.Fatal("Publish after Close succeeded")
		}
		refresh(r)
		expectSent(t, w.take(), 0)
		if len(r.Active()) != 0 {
			t.Fatalf("%d services registered after close", len(r.Active()))
		}
		if n := len(warnings(logs)); n != 0 {
			t.Fatalf("%d warnings, want 0", n)
		}
	})
	t.Run("logs nothing above debug level when the server closes during a refresh", func(t *testing.T) {
		t.Parallel()
		r, _, _ := newGoodbyeFixture(t)
		logs := withLogs(r)
		refresh(r)
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		if n := len(warnings(logs)); n != 0 {
			t.Fatalf("%d warnings, want 0", n)
		}
	})
	t.Run("sends no announcement when the server closes before it goes out", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		r.mu.Lock()
		r.announceLocked(nil, true)
		r.mu.Unlock()
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		clk.Advance(time.Second)
		for _, p := range w.take() {
			if hasPositive(p.msg) {
				t.Errorf("announced after close: %v", summarize(p.msg.Answer))
			}
		}
	})
}

// "returns the same promise from every close, unregisters its names and
// stops truncated queries" (MdnsServerTest.ts:3214-3235): the truncated query
// held for its continuation is dropped by Close; nothing is answered and nothing is
// logged above debug. The same promise is JavaScript; the names are
// BD-Matter-MdnsRelevancePreFilter.
func TestMdnsServerCloseStopsTruncatedQueries(t *testing.T) {
	t.Parallel()
	r, w, clk := newServerFixture()
	logs := withLogs(r)
	q := anyQuery()
	q.Truncated = true
	deliver(t, r, q, 1, dummySource)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	expectSent(t, w.take(), 0)
	if n := len(warnings(logs)); n != 0 {
		t.Fatalf("%d warnings, want 0", n)
	}
}

// "ignores a query on an interface whose details cannot be read"
// (MdnsServerTest.ts:2534-2547): a query on an interface the responder reads
// no addresses for is not answered. matter.js also logs a notice there; the
// responder logs nothing (answer.go:282-285).
func TestMdnsServerGoodbyeIgnoresQueryOnUnreadableInterface(t *testing.T) {
	t.Parallel()
	r, w, clk := newGoodbyeFixture(t)
	deliver(t, r, queryMsg([]dns.Question{question(gbWindow, dns.TypeSRV, false)}), 9, clientSource)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	noPositive := slices.IndexFunc(w.take(), func(p sentPacket) bool { return hasPositive(p.msg) })
	if noPositive >= 0 {
		t.Fatal("answered a query on an interface without addresses")
	}
}

// The two races of a registration against a withdrawal's goodbye
// (MdnsServerTest.ts:2018-2053), in their sequential form: the responder
// builds a goodbye under its mutex, so the registration comes after it; the
// host address the wire carries last is the new service's, with its full TTL.
func TestMdnsServerGoodbyeHostAddressAfterReregistration(t *testing.T) {
	t.Parallel()
	lastHostTTL := func(t *testing.T, ps []sentPacket) uint32 {
		t.Helper()
		hs := hostRecords(answersOf(ps))
		if len(hs) == 0 {
			t.Fatal("no host address sent")
		}
		return hs[len(hs)-1].Header().Ttl
	}
	next := func() []dns.RR { return gbServiceRecords(gbNextWindow, recordTTL) }
	t.Run("ends with the host address of a service registered after the first goodbye", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newGoodbyeFixture(t)
		setGen(r, "srv-only", func() []dns.RR { return []dns.RR{srvRec("srv-only.b.c.d.", 1234, gbHost)} })
		withdrawKey(r, "foo")
		broadcastKey(r)
		w.take()
		withdrawKey(r, "srv-only")
		setGen(r, "next", next)
		broadcastKey(r, "next")
		withdrawKey(r, "window")
		clk.Advance(time.Second)
		if ttl := lastHostTTL(t, w.take()); ttl != recordTTL {
			t.Fatalf("last host address TTL %d, want %d", ttl, recordTTL)
		}
	})
	t.Run("keeps the host address of a service registered right after the last one was withdrawn", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newGoodbyeFixture(t)
		withdrawKey(r, "foo")
		w.take()
		withdrawKey(r, "window")
		setGen(r, "next", next)
		broadcastKey(r, "next")
		if ttl := lastHostTTL(t, w.take()); ttl != recordTTL {
			t.Fatalf("last host address TTL %d, want %d", ttl, recordTTL)
		}
	})
}

// "logs at debug level when withdrawing a service while the server
// closes" (MdnsServerTest.ts:3200-3212): a withdrawal after Close logs nothing
// above debug. The responder's Withdraw then finds no service
// (ErrServiceNotFound) and logs nothing at all; matter.js logs a debug line
// carrying a ClosedError.
func TestMdnsServerCloseWithdrawQuiet(t *testing.T) {
	t.Parallel()
	r, w, _ := newWiredResponder(map[int][]string{1: {dummyIP}})
	svc := operationalFixture(port1)
	if err := r.Publish(context.Background(), svc, EventStartup); err != nil {
		t.Fatal(err)
	}
	w.take()
	logs := withLogs(r)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Withdraw(context.Background(), svc.InstanceName, svc.ServiceType); !errors.Is(err, ErrServiceNotFound) {
		t.Fatalf("Withdraw: %v, want ErrServiceNotFound", err)
	}
	if n := len(warnings(logs)); n != 0 {
		t.Fatalf("%d log lines above debug, want 0", n)
	}
}

// "keeps no registration whose generator throws" (MdnsServerTest.ts:3650-3666): the
// responder builds records from a Service, so the counterpart of a failing
// generator is a Service Publish refuses (Validate, responder.go:294-296):
// nothing is kept and the next broadcast logs nothing above debug.
func TestMdnsServerRefusedPublishKeepsNothing(t *testing.T) {
	t.Parallel()
	r, w, _ := newWiredResponder(hostLinks)
	if err := r.Publish(context.Background(), operationalFixture(port1), EventStartup); err != nil {
		t.Fatal(err)
	}
	w.take()
	if err := r.Publish(context.Background(), Service{InstanceName: "bad"}, EventStartup); err == nil {
		t.Fatal("Publish of an invalid service succeeded")
	}
	logs := withLogs(r)
	r.TriggerReannounce(context.Background())
	w.take()
	if n := len(r.Active()); n != 1 {
		t.Fatalf("%d services kept, want 1", n)
	}
	if n := len(warnings(logs)); n != 0 {
		t.Fatalf("%d log lines above debug, want 0", n)
	}
	_ = r.Close()
}
