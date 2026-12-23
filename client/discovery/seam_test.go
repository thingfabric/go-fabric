// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/miekg/dns"

	fabricclock "thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/mdns"
)

// The functions below are the only place in the package's tests that knows
// how the cache runs its work and which containers it keeps its state in;
// every other test goes through them or through the exported methods.

// inTurn runs fn as one turn of the cache — the unit in which one exported
// call, one received packet or one timer runs — and returns once fn and
// everything it caused have run.
func inTurn(t *testing.T, n *Names, fn func()) {
	t.Helper()
	if !n.turn(fn) {
		t.Fatal("a turn on a closed cache")
	}
}

// settled waits until the turns begun so far have ended and what they send
// and tell has been handed out; on a closed cache they have.
func settled(n *Names) {
	n.turn(func() {})
	n.outbox.Deliver(true)
}

// receiveNow processes one response as the cache's reader does; a closed
// cache takes none.
func receiveNow(n *Names, r mdns.QueryResponse) {
	n.turn(func() { n.handleMessage(r) })
}

// nameCount is how many names the cache holds, those without a record
// included.
func nameCount(t *testing.T, n *Names) (count int) {
	t.Helper()
	inTurn(t, n, func() { count = n.names.len() })
	return count
}

// deviceCount is how many devices the scanner keeps, those without an
// address included.
func deviceCount(t *testing.T, s *Scanner) (count int) {
	t.Helper()
	inTurn(t, s.names, func() { count = len(s.devices()) })
	return count
}

// speculativeCount is how many pointed-to instances the scanner asks for.
func speculativeCount(t *testing.T, s *Scanner) (count int) {
	t.Helper()
	inTurn(t, s.names, func() { count = len(s.asked) })
	return count
}

// pendingCount is how many instances wait for a TXT that makes them a device.
func pendingCount(t *testing.T, s *Scanner) (count int) {
	t.Helper()
	inTurn(t, s.names, func() {
		for _, in := range s.instances.values() {
			if in.service != nil && in.device == nil {
				count++
			}
		}
	})
	return count
}

// newBrowse is a browse of service type st that has not started.
func newBrowse(n *Names, st string) *browse {
	return &browse{n: n, st: st, instances: newOmap[string, *browsed](), hosts: map[string]bool{}}
}

// instanceCount is how many instances the browse follows.
func instanceCount(t *testing.T, b *browse) (count int) {
	t.Helper()
	inTurn(t, b.n, func() { count = b.instances.len() })
	return count
}

// changeObservers is how many observers follow the changes of svc.
func changeObservers(t *testing.T, svc *Service) (count int) {
	t.Helper()
	inTurn(t, svc.names, func() { count = svc.changed.Len() })
	return count
}

// TestSeam_ClosedCacheRunsNothing: a closed cache takes no more turns, and
// says so to its own code.
func TestSeam_ClosedCacheRunsNothing(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	_ = n.Close()
	if n.turn(func() { t.Error("ran") }) {
		t.Fatal("a turn on a closed cache")
	}
	if n.open() {
		t.Fatal("a closed cache is open")
	}
}

// TestSeam_EachServiceSpeaksOnceInATurn: a turn ends after each service
// that changed has told its observers once, and sends one query, here with
// every service's change asking for a further host.
func TestSeam_EachServiceSpeaksOnceInATurn(t *testing.T) {
	t.Parallel()
	for _, services := range []int{0, 1, 2, 7} {
		n, conn, _ := testNames(t)
		var answers []dns.RR
		for i := range services {
			qname := fmt.Sprintf("%016X-%016X._matter._tcp.local", 1, i+1)
			svc := NewService(n, qname)
			inTurn(t, n, func() { svc.startResolution() })
			answers = append(answers, srvRR(qname, fmt.Sprintf("host%d.local", i), 5540, 120, true), txtRR(qname, 120, true, "SII=500"))
		}
		conn.reset()
		n.mu.Lock()
		n.solicitor.solicit(&solicitation{name: n.get(instQ), types: []mdns.DNSType{mdns.DNSTypeSRV}})
		m := new(dns.Msg)
		m.Response, m.Answer = true, answers
		b, err := m.Pack()
		if err != nil {
			t.Fatal(err)
		}
		n.handleMessage(mdns.QueryResponse{Msg: b})
		told := n.settle()
		n.mu.Unlock()
		n.outbox.Deliver(false)
		if told != services {
			t.Errorf("%d services: %d told their observers", services, told)
		}
		if got := len(conn.queries(t)); got != 1 {
			t.Errorf("%d services: %d packets, want 1", services, got)
		}
	}
}

// TestSeam_TimerStoppedWhileItWaits: a timer that has fired and waits for
// the lock does nothing when the turn in progress stops it.
func TestSeam_TimerStoppedWhileItWaits(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	var stopped *timer
	ran := make(chan string, 2)
	inTurn(t, n, func() {
		stopped = n.after(time.Second, func() { ran <- "stopped" })
		n.after(time.Second, func() { ran <- "other" })
	})
	n.mu.Lock()
	armed := clk.Pending()
	advanced := make(chan struct{})
	go func() { defer close(advanced); clk.Advance(time.Second) }()
	waitFor(t, func() bool { return clk.Pending() < armed }) // the first has fired
	stopped.stop()
	n.mu.Unlock()
	<-advanced // both have run or given up
	if got := <-ran; got != "other" || len(ran) != 0 {
		t.Fatalf("the %s timer ran first, %d more", got, len(ran))
	}
}

// TestSeam_StreamThatFindsTheCacheClosed: an address stream on its way to
// read the changed set when the cache closes ends there; the addresses a
// closed cache does not tell are no deletions.
func TestSeam_StreamThatFindsTheCacheClosed(t *testing.T) {
	t.Parallel()
	for range 100 { // the stream or Close gets the lock first
		n, _, _ := testNames(t)
		deliver(t, n, 0, []dns.RR{srvRR(instQ, "host.local", 5540, 120, true), aaaaRR("host.local", "fd00::1", 120, true)})
		svc := NewService(n, instQ)
		stream := svc.AddressChanges(t.Context())
		<-stream
		n.mu.Lock()
		svc.emitChanged()
		closed := make(chan struct{})
		go func() { defer close(closed); _ = n.Close() }()
		for range 20 {
			runtime.Gosched()
		}
		n.mu.Unlock()
		for c := range stream {
			t.Fatalf("the end of the cache told %+v", c)
		}
		<-closed
	}
}

// TestSeam_TimersDueTogether: the timers due at one instant run in one
// turn, in the order they were armed, without one that another of them
// stops; a timer due a millisecond later is a turn of its own.
func TestSeam_TimersDueTogether(t *testing.T) {
	t.Parallel()
	n, conn, clk := testNames(t)
	var ran []string
	inTurn(t, n, func() {
		ask := func(name string) {
			ran = append(ran, name)
			n.solicitor.solicit(&solicitation{name: n.get(name + ".local"), types: []mdns.DNSType{mdns.DNSTypeA}})
		}
		var stopped *timer
		n.after(time.Second+time.Millisecond, func() { ask("later") })
		n.after(time.Second, func() { ask("first"); stopped.stop() })
		stopped = n.after(time.Second, func() { ask("stopped") })
		n.after(time.Second, func() { ask("second") })
	})
	clk.advance(n, time.Second)
	if want := []string{"first", "second"}; !slices.Equal(ran, want) || len(conn.queries(t)) != 1 {
		t.Fatalf("ran %v in %d queries, want %v in one", ran, len(conn.queries(t)), want)
	}
	clk.advance(n, time.Millisecond)
	if len(ran) != 3 || len(conn.queries(t)) != 2 {
		t.Fatalf("ran %v in %d queries, want the later one in a second", ran, len(conn.queries(t)))
	}
}

// TestSeam_TimersOfATurnShareItsInstant: also on the wall clock, which
// moves on while a turn runs.
func TestSeam_TimersOfATurnShareItsInstant(t *testing.T) {
	t.Parallel()
	n := newNames(newFakeConn(), nil, namesConfig{clock: fabricclock.System{}})
	t.Cleanup(func() { _ = n.Close() })
	inTurn(t, n, func() {
		a, b := n.after(time.Hour, func() {}), n.after(time.Hour, func() {})
		if a.due != b.due {
			t.Errorf("due at %v and %v", a.due, b.due)
		}
	})
}
