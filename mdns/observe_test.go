// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package mdns

import (
	"context"
	"net"
	"slices"
	"strings"
	"sync"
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
	r.SetObserver(o.add)
	svc := operationalFixture(port1)
	if err := r.Publish(context.Background(), svc); err != nil {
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

	w.setFail(func(*dns.Msg) reach { return reachFailed })
	r.ServiceConnected(svc.InstanceName, svc.ServiceType)
	if err := r.Publish(context.Background(), operationalFixture(port1+1)); err != nil {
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
// observe, and clearing it stops the reports.
func TestResponderObserverUnset(t *testing.T) {
	t.Parallel()
	r, _, clk := newWiredResponder(map[int][]string{1: {dummyIP}})
	t.Cleanup(func() { _ = r.Close() })
	if r.observing() {
		t.Fatal("observing without an observer")
	}
	o := &observed{}
	r.SetObserver(o.add)
	r.SetObserver(nil)
	if err := r.Publish(context.Background(), operationalFixture(port1)); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Second)
	if n := len(o.of(ResponderAnnounced)); n != 0 {
		t.Errorf("%d events after the observer was cleared", n)
	}
}
