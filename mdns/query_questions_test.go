// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/miekg/dns"
)

// TestRelevantQuestions: of a query's questions those are gone through that a
// record matches, each once, and of the others one of each kind that decides
// how the query is answered.
func TestRelevantQuestions(t *testing.T) {
	t.Parallel()
	r, _, _ := newWiredResponder(map[int][]string{1: {"192.168.1.10"}})
	setRecords(r, "foo", fooPTR(), fooSRV(), fooTXT(), fooA())
	r.mu.Lock()
	lr := r.recordsForLocked(1, r.addrsOf(1))
	r.mu.Unlock()

	srv, srvQU := question(dummyQName, dns.TypeSRV, false), question(dummyQName, dns.TypeSRV, true)
	other, otherQU, otherA := question("x.local", dns.TypeSRV, false), question("x.local", dns.TypeSRV, true), question("x.local", dns.TypeA, false)
	want := []dns.Question{srv, srvQU, question(dummyQName, dns.TypeANY, false), other, otherQU, otherA}
	in := slices.Clone(want)
	upper := srv
	upper.Name = strings.ToUpper(srv.Name)
	in = append(in, upper, srv)
	for i := range 700 {
		in = append(in, question(fmt.Sprintf("n%d.local", i), dns.TypePTR, false), question(fmt.Sprintf("n%d.local", i), dns.TypeAAAA, false), question(dummyQName, uint16(1000+i), true)) //nolint:gosec // G115: below 1700
	}
	if got := lr.relevant(in); !slices.Equal(got, want) {
		t.Errorf("%d questions left of %d: %v, want %v", len(got), len(in), got, want)
	}
}

// TestResponder_AQuestionAskedManyTimesIsAnsweredOnce: a packet full of one
// question gets the answer the question gets.
func TestResponder_AQuestionAskedManyTimesIsAnsweredOnce(t *testing.T) {
	t.Parallel()
	answered := func(n int) []sentPacket {
		r, w, _ := newWiredResponder(map[int][]string{1: {"192.168.1.10"}})
		setRecords(r, "foo", fooPTR(), fooSRV(), fooTXT(), fooA())
		m := queryMsg(slices.Repeat([]dns.Question{question(dummyQName, dns.TypeANY, false)}, n))
		m.Compress = true
		deliver(t, r, m, 1, nil)
		return w.take()
	}
	one, many := answered(1), answered(1400)
	if len(one) != 1 || !reflect.DeepEqual(one, many) {
		t.Fatalf("1400 questions got %v, one got %v", many, one)
	}
}
