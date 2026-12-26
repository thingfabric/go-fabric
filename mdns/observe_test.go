// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns

import (
	"context"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// observed collects a responder's events.
type observed struct {
	mu sync.Mutex
	es []ResponderEvent
}

func (o *observed) add(e ResponderEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.es = append(o.es, e)
}

func (o *observed) of(kind ResponderEventKind) []ResponderEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []ResponderEvent
	for i := range o.es {
		if o.es[i].Kind == kind {
			out = append(out, o.es[i])
		}
	}
	return out
}

// TestResponderObserverReportsAnnouncementsAndQueries: the observer hears
// an announcement with its instance and reach, a failed send as reach
// "failed", and a query for an owned name with its source.
func TestResponderObserverReportsAnnouncementsAndQueries(t *testing.T) {
	t.Parallel()
	r, w, clk := newWiredResponder(map[int][]string{1: {dummyIP}})
	t.Cleanup(func() { _ = r.Close() })
	o := &observed{}
	t.Cleanup(r.OnObserve(o.add))
	svc := operationalFixture(port1)
	if err := r.Publish(context.Background(), svc, EventStartup); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Second)
	w.take()
	ann := o.of(ResponderAnnounced)
	if len(ann) == 0 || !slices.Contains(ann[0].Instances, svc.InstanceName) || ann[0].Reach != "all" {
		t.Fatalf("announcements %+v, want one of %q reaching all", ann, svc.InstanceName)
	}
	if ann[0].At.IsZero() {
		t.Error("announcement without a time")
	}

	src := &net.UDPAddr{IP: net.ParseIP("fe80::99"), Port: 5353}
	qname := svc.InstanceName + "." + ServiceTypeOperational + ".local."
	deliver(t, r, queryMsg([]dns.Question{question(qname, dns.TypeSRV, false)}), 1, src)
	qs := o.of(ResponderQuery)
	if len(qs) != 1 || len(qs[0].Names) != 1 || !strings.EqualFold(qs[0].Names[0], qname) || qs[0].Source.Port() != 5353 {
		t.Fatalf("queries %+v, want one for %s from %s", qs, qname, src)
	}

	w.setFail(func(*dns.Msg) Reach { return ReachFailed })
	r.ServiceConnected(svc.InstanceName, svc.ServiceType)
	if err := r.Publish(context.Background(), operationalFixture(port1+1), EventStartup); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Second)
	failed := false
	for _, e := range o.of(ResponderAnnounced) {
		failed = failed || e.Reach == "failed"
	}
	if !failed {
		t.Errorf("announcements %+v, want one with reach failed", o.of(ResponderAnnounced))
	}
}

// TestResponderObserverUnset: a responder without an observer does not
// observe, and removing it — twice is safe — stops the reports.
func TestResponderObserverUnset(t *testing.T) {
	t.Parallel()
	r, _, clk := newWiredResponder(map[int][]string{1: {dummyIP}})
	t.Cleanup(func() { _ = r.Close() })
	if r.observing() {
		t.Fatal("observing without an observer")
	}
	o := &observed{}
	stop := r.OnObserve(o.add)
	stop()
	stop()
	if err := r.Publish(context.Background(), operationalFixture(port1), EventStartup); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Second)
	if n := len(o.of(ResponderAnnounced)); n != 0 {
		t.Errorf("%d events after the observer was cleared", n)
	}
	if r.observing() {
		t.Error("observing after the observer was removed")
	}
}

// TestResponderObserversOutsideTheLock: every observer hears each event
// in registration order, after the responder released its lock — an
// observer may call the responder — and one that panics neither stops
// the others nor the responder.
func TestResponderObserversOutsideTheLock(t *testing.T) {
	t.Parallel()
	r, _, clk := newWiredResponder(map[int][]string{1: {dummyIP}})
	t.Cleanup(func() { _ = r.Close() })
	var order []string
	var mu sync.Mutex
	t.Cleanup(r.OnObserve(func(e ResponderEvent) {
		mu.Lock()
		order = append(order, "first")
		mu.Unlock()
		// Under the responder's lock this would deadlock.
		r.ServiceConnected("nobody", ServiceTypeOperational)
		panic("observer fails")
	}))
	second := &observed{}
	t.Cleanup(r.OnObserve(func(e ResponderEvent) {
		mu.Lock()
		order = append(order, "second")
		mu.Unlock()
		second.add(e)
	}))
	if err := r.Publish(context.Background(), operationalFixture(port1), EventStartup); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Second)
	if len(second.of(ResponderAnnounced)) == 0 {
		t.Fatal("the second observer heard no announcement after the first panicked")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) < 2 || order[0] != "first" || order[1] != "second" {
		t.Fatalf("order %v, want first then second", order)
	}
	if err := r.Publish(context.Background(), operationalFixture(port1+1), EventStartup); err != nil {
		t.Fatalf("the responder after a panicking observer: %v", err)
	}
}

// TestResponderObserverInterfaceChange: an interface change is told per
// interface against the addresses its last publication carried — a gain
// when it holds a new address, a loss when it only lost some.
func TestResponderObserverInterfaceChange(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		addrs []string
		want  InterfaceChange
	}{
		{"gained", []string{"10.0.0.2", "2001:db8:1::10", "2001:db8:2::10"}, ChangeGained},
		{"lost", []string{"10.0.0.2"}, ChangeLost},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, w, clk := newWiredResponder(map[int][]string{1: {"10.0.0.2", "2001:db8:1::10"}})
			t.Cleanup(func() { _ = r.Close() })
			o := &observed{}
			t.Cleanup(r.OnObserve(o.add))
			if err := r.Publish(context.Background(), operationalFixture(port1), EventStartup); err != nil {
				t.Fatal(err)
			}
			clk.Advance(2 * time.Second)
			w.take()
			w.setAddrs(1, c.addrs...)
			r.CheckInterfaces()
			got := o.of(ResponderInterfacesChanged)
			if len(got) != 1 || got[0].Change != c.want || got[0].Interface == "" {
				t.Fatalf("changes %+v, want one %s on the interface", got, c.want)
			}
		})
	}
}

// TestResponderObserverHearsOneEventAtATime: events of two goroutines are
// told one after the other, in the order the responder produced them, and
// while an observer is busy at most [maxObservedPending] wait for it.
func TestResponderObserverHearsOneEventAtATime(t *testing.T) {
	t.Parallel()
	r, _, clk := newWiredResponder(map[int][]string{1: {dummyIP}})
	t.Cleanup(func() { _ = r.Close() })
	entered, release := make(chan struct{}), make(chan struct{})
	var running, overlaps atomic.Int32
	var names []string
	first := true
	t.Cleanup(r.OnObserve(func(e ResponderEvent) {
		if running.Add(1) != 1 {
			overlaps.Add(1)
		}
		defer running.Add(-1)
		names = append(names, e.Interface)
		if first {
			first = false
			close(entered)
			<-release
		}
	}))
	tell := func(name string) {
		clk.Advance(0)
		r.mu.Lock()
		r.observeLocked(ResponderEvent{Kind: ResponderQuery, Interface: name})
		r.unlock()
	}
	done := make(chan struct{})
	go func() { defer close(done); tell("0") }()
	<-entered
	for i := range maxObservedPending + 10 {
		tell(strconv.Itoa(i + 1))
	}
	if n := running.Load(); n != 1 || overlaps.Load() != 0 {
		t.Fatalf("%d observer calls at once, %d overlapped", n, overlaps.Load())
	}
	close(release)
	<-done
	want := make([]string, 1, 1+maxObservedPending)
	want[0] = "0"
	for i := range maxObservedPending {
		want = append(want, strconv.Itoa(i+11))
	}
	if !slices.Equal(names, want) {
		t.Fatalf("told %d events, the second %q, the last %q; want %d from 11 on", len(names), names[1], names[len(names)-1], len(want))
	}
}
