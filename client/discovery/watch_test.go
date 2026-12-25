// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/mdns"
)

const (
	brInst = "Kitchen BR._meshcop._udp.local"
	brHost = "kitchen-br.local"
)

// TestIngress_BorderRouterInstancesEnterTheCache: a _meshcop instance's
// records enter the cache without a browse and without a filter of a
// caller's; in matter.js the border-router registry adds that filter
// (suffixFilter, BorderRouterRegistry.ts:121-126 at effbe2151). A
// browse of Matter's operational type returns the operational instance its
// PTR names, not the border router's.
func TestIngress_BorderRouterInstancesEnterTheCache(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	deliver(t, n, 0,
		[]dns.RR{srvRR(brInst, brHost, 49154, 120, true), txtRR(brInst, 4500, true, "nn=Home", "vn=ACME")},
		aaaaRR(brHost, "fd00::1", 120, true),
		srvRR("aabbccddeeff0011._trel._udp.local", brHost, 12345, 120, true),
	)
	if !n.Has(brInst) || !n.Has("aabbccddeeff0011._trel._udp.local") {
		t.Fatal("the border router's instances are not cached")
	}
	const opInst = "AABBCCDDEEFF0011-0000000000000001._matter._tcp.local"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := startBrowse(ctx, n, "_matter._tcp.local")
	waitFor(t, func() bool { return asked(t, conn, "_matter._tcp.local", mdns.DNSTypePTR) })
	inject(t, conn, 0,
		[]dns.RR{ptrRR("_matter._tcp.local", opInst, 4500)},
		srvRR(opInst, "node.local", 5540, 120, true),
		aaaaRR("node.local", "fd00::2", 120, true),
	)
	waitFor(t, func() bool { return n.Has(opInst) })
	cancel()
	r := <-done
	if r.err != nil || len(r.instances) != 1 || r.instances[0].QName != opInst {
		t.Fatalf("a _matter browse returned %+v, want only %s", r, opInst)
	}
}

// TestWatch reports a matching name when it is discovered (one cached
// already, at once), after each change and once it is gone, nothing for
// another type, and nothing after stop.
func TestWatch(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	deliver(t, n, 0, []dns.RR{srvRR(brInst, brHost, 49154, 120, true)})

	var mu sync.Mutex
	var states []NameState
	stop := n.Watch([]string{"._MESHCOP._udp.local"}, func(st NameState) {
		mu.Lock()
		states = append(states, st)
		mu.Unlock()
	})
	snapshot := func() []NameState {
		mu.Lock()
		defer mu.Unlock()
		return append([]NameState(nil), states...)
	}
	if s := snapshot(); len(s) != 1 || !s[0].Discovered || s[0].QName != brInst || s[0].SRVTarget() != brHost {
		t.Fatalf("the cached instance: %+v", s)
	}
	deliver(t, n, 0, []dns.RR{txtRR(brInst, 4500, true, "nn=Home")})
	s := snapshot()
	if len(s) != 2 {
		t.Fatalf("after the TXT: %+v", s)
	}
	if nn, ok := s[1].Parameters.Get("nn"); !ok || nn != "Home" {
		t.Fatalf("parameters %v", s[1].Parameters)
	}
	if raw, ok := s[1].Parameters.Raw("NN"); !ok || string(raw) != "Home" {
		t.Fatalf("raw %q %v", raw, ok)
	}
	deliver(t, n, 0, []dns.RR{srvRR("node._matter._tcp.local", "node.local", 5540, 120, true)})
	if len(snapshot()) != 2 {
		t.Fatal("a _matter name was reported")
	}
	clk.advance(n, 3*time.Hour)
	s = snapshot()
	if last := s[len(s)-1]; last.Discovered || last.QName != brInst || last.SRVTarget() != "" {
		t.Fatalf("after expiry: %+v", last)
	}
	before := len(s)
	deliver(t, n, 0, []dns.RR{srvRR(brInst, brHost, 49154, 120, true)})
	if s = snapshot(); len(s) != before+1 || !s[len(s)-1].Discovered {
		t.Fatalf("the rediscovered instance: %+v", s)
	}
	stop()
	stop()
	deliver(t, n, 0, []dns.RR{txtRR(brInst, 4500, true, "nn=Other")})
	if len(snapshot()) != before+1 {
		t.Fatal("reported after stop")
	}
}

// TestWatch_OnAClosedCache returns a stop that does nothing.
func TestWatch_OnAClosedCache(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	_ = n.Close()
	n.Watch([]string{"._meshcop._udp.local"}, func(NameState) { t.Error("called") })()
}
