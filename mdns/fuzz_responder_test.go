// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns

import (
	"net"
	"slices"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// unicastOnly reports whether every question has the unicast-response bit.
func unicastOnly(questions []dns.Question) bool {
	return !slices.ContainsFunc(questions, func(q dns.Question) bool { return q.Qclass&classCacheFlush == 0 })
}

// FuzzResponderReceive feeds the responder two datagrams any host on the link
// can send, and lets the time pass in which it answers. Invariants: it does not
// panic; it sends responses only, with records of its own services; it holds no
// query past its wait; and the questions it goes through are answered as all of
// the packet's are.
func FuzzResponderReceive(f *testing.F) {
	pack := func(m *dns.Msg) []byte {
		b, err := m.Pack()
		if err != nil {
			f.Fatal(err)
		}
		return b
	}
	truncated := queryMsg([]dns.Question{question(dummyQName, dns.TypeANY, false)})
	truncated.Truncated = true
	f.Add(pack(anyQuery()), []byte{})
	f.Add(pack(truncated), pack(queryMsg(nil, fooPTR(), fooA())))
	f.Add(pack(queryMsg([]dns.Question{question(dummyQName, dns.TypeSRV, true), question("other.local", dns.TypeA, false), question(dummyQName, dns.TypeSRV, true)})), pack(anyQuery()))
	f.Add([]byte{1}, make([]byte, 12))
	src := &net.UDPAddr{IP: net.IPv4(192, 168, 1, 50), Port: 5353}
	f.Fuzz(func(t *testing.T, first, second []byte) {
		if len(first) > 9000 || len(second) > 9000 {
			return
		}
		r, w, clk := newWiredResponder(map[int][]string{1: {"192.168.1.10"}})
		own := []dns.RR{fooPTR(), fooSRV(), fooTXT(), fooA()}
		setRecords(r, "foo", own...)
		w.take()
		for _, b := range [][]byte{first, second} {
			r.receive(b, 1, src)
			clk.Advance(150 * time.Millisecond)
		}
		clk.Advance(truncatedMaxWait + time.Second)
		for _, p := range w.take() {
			if !p.msg.Response {
				t.Fatalf("sent a message that is no response: %v", p.msg)
			}
			for _, rr := range slices.Concat(p.msg.Answer, p.msg.Extra) {
				if !slices.ContainsFunc(own, func(o dns.RR) bool { return recordIdentity(o) == recordIdentity(rr) }) {
					t.Fatalf("sent a record of no service: %v", rr)
				}
			}
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if n := len(r.answers.truncated); n != 0 {
			t.Fatalf("%d queries are held past their wait", n)
		}
		m := new(dns.Msg)
		if m.Unpack(first) != nil {
			return
		}
		lr := r.recordsForLocked(1, r.addrsOf(1))
		few := lr.relevant(m.Question)
		answers, additional := answerSections(m.Question, m.Answer, own)
		fewAnswers, fewAdditional := answerSections(few, m.Answer, own)
		if !slices.Equal(answers, fewAnswers) || !slices.Equal(additional, fewAdditional) || unicastOnly(m.Question) != unicastOnly(few) {
			t.Fatalf("the questions %v are answered otherwise than %v", few, m.Question)
		}
	})
}
