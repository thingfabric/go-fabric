// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package brdiscovery

import (
	"encoding/hex"
	"fmt"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/mdns"
)

// stubNames is the DNS-SD cache of the registry tests, as matter.js's
// StubDnssdNames is BorderRouterRegistryTest.ts's: a test hands the
// registry an instance's state directly.
type stubNames struct {
	suffixes []string
	fn       func(discovery.NameState)
	stopped  bool
	hosts    map[string]*stubHost // by lower-case name
}

// stubHost is an SRV target with its addresses and the observers on it.
type stubHost struct {
	name      string
	addresses []netip.Addr
	observers map[int]func(discovery.HostState)
	next      int
}

func (s *stubNames) host(name string) *stubHost {
	key := strings.ToLower(name)
	if s.hosts[key] == nil {
		if s.hosts == nil {
			s.hosts = map[string]*stubHost{}
		}
		s.hosts[key] = &stubHost{name: name, observers: map[int]func(discovery.HostState){}}
	}
	return s.hosts[key]
}

func (s *stubNames) Host(name string) discovery.HostState {
	return discovery.HostState{Host: name, Addresses: s.host(name).addresses}
}

func (s *stubNames) WatchHost(name string, fn func(discovery.HostState)) func() {
	h := s.host(name)
	id := h.next
	h.next++
	h.observers[id] = fn
	return func() { delete(h.observers, id) }
}

// setAddresses gives a host its addresses; emit tells its observers.
func (s *stubNames) setAddresses(name string, addresses ...string) *stubHost {
	h := s.host(name)
	h.addresses = addrs(addresses...)
	return h
}

func (h *stubHost) emit() {
	for _, fn := range h.observers {
		fn(discovery.HostState{Host: h.name, Addresses: h.addresses})
	}
}

func addrs(ss ...string) []netip.Addr {
	if len(ss) == 0 {
		return nil
	}
	out := make([]netip.Addr, 0, len(ss))
	for _, s := range ss {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func (s *stubNames) Watch(suffixes []string, fn func(discovery.NameState)) func() {
	s.suffixes, s.fn = suffixes, fn
	return func() { s.stopped = true }
}

// txt is an instance's TXT: hex for the binary keys (the stub of the
// matter.js test writes them so), text for the rest.
type txt map[string]string

func (s *stubNames) discover(t *testing.T, qname string, entries txt, srvTarget string) {
	t.Helper()
	s.fn(instanceState(t, qname, entries, srvTarget))
}

// instanceState is a discovered instance's state as discover hands it on.
func instanceState(t *testing.T, qname string, entries txt, srvTarget string) discovery.NameState {
	t.Helper()
	p := discovery.Parameters{}
	for k, v := range entries {
		if slices.Contains([]string{"xa", "xp", "ai", "dd", "sb", "at", "pt"}, k) {
			b, err := hex.DecodeString(v)
			if err != nil {
				t.Fatal(err)
			}
			p[k] = b
			continue
		}
		p[k] = []byte(v)
	}
	st := discovery.NameState{QName: qname, Parameters: p, Discovered: true}
	if srvTarget != "" {
		st.Records = append(st.Records, discovery.Record{Name: qname, Type: mdns.DNSTypeSRV, SRV: mdns.DNSSRV{Target: srvTarget, Port: 49154}})
	}
	return st
}

func (s *stubNames) gone(qname string) { s.fn(discovery.NameState{QName: qname}) }

const (
	brXA      = "AABBCCDDEEFF0011"
	brMeshcop = "Kuche._meshcop._udp.local"
	brTrel    = "aabbccddeeff0011._trel._udp.local"
)

func newTestRegistry(t *testing.T) (*Registry, *stubNames, *clocktest.Fake) {
	t.Helper()
	stub := &stubNames{}
	clk := clocktest.New(time.Unix(1000, 0))
	r := newRegistry(stub, Config{Clock: clk})
	t.Cleanup(r.Close)
	return r, stub, clk
}

func (r *Registry) sourcesOf(xa string) []Source {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.entries.Get(xa); ok {
		return slices.Clone(e.Sources)
	}
	return nil
}

func makeXA(i int) string { return fmt.Sprintf("%016X", 0xAA00000000000000+uint64(i)) }

// TestBorderRouterRegistryParityMatterJS ports matter.js
// packages/thread-br-client/test/BorderRouterRegistryTest.ts at 2fc8945be by
// meaning: TXT parsing, the TREL fallback, merging, the meshcop precedence,
// the addresses of the SRV target, source loss, expiry, eviction, the
// events, and stop as Close. The cases of start have no subject here (the
// package doc's "Left out").
func TestBorderRouterRegistryParityMatterJS(t *testing.T) {
	t.Parallel()

	// BorderRouterRegistryTest.ts:23-25, :56-62.
	t.Run("starts empty; get misses an unknown xa and folds case", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		if len(r.List()) != 0 {
			t.Fatal("not empty")
		}
		if !slices.Equal(stub.suffixes, []string{"._meshcop._udp.local", "._trel._udp.local"}) {
			t.Fatalf("watched %v", stub.suffixes)
		}
		if _, ok := r.Get(brXA); ok {
			t.Fatal("unknown xa found")
		}
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "")
		if _, ok := r.Get("aabbccddeeff0011"); !ok {
			t.Fatal("lower-case xa not folded")
		}
	})

	// BorderRouterRegistryTest.ts:77-118.
	t.Run("creates a meshcop entry with parsed fields and sorted addresses", func(t *testing.T) {
		t.Parallel()
		r, stub, clk := newTestRegistry(t)
		stub.setAddresses("Kuche.local", "192.168.1.10", "fd00::1", "2001:db8::5", "fe80::abcd%eth0")
		stub.discover(t, brMeshcop, txt{
			"xa": "aabbccddeeff0011", "xp": "1122334455667788", "nn": "MyNetwork", "vn": "ACME", "mn": "BR-100",
			"tv": "1.3.0", "dd": "deadbeef", "sb": "00000010", "at": "0000000000000001", "pt": "12345678", "dn": "domain.example",
		}, "Kuche.local")
		want := []Entry{{
			ExtAddress: brXA, ExtPanID: "1122334455667788", NetworkName: "MyNetwork", VendorName: "ACME", ModelName: "BR-100",
			HostName: "Kuche.local", Addresses: addrs("192.168.1.10", "2001:db8::5", "fd00::1", "fe80::abcd%eth0"), MeshCoPPort: 49154,
			ThreadVersion: "1.3.0", BorderAgentID: "DEADBEEF", StateBitmap: "00000010", ActiveTimestamp: "0000000000000001",
			PartitionID: "12345678", DomainName: "domain.example", Sources: []Source{SourceMeshCoP}, LastSeen: clk.Now(),
		}}
		if list := r.List(); !reflect.DeepEqual(list, want) {
			t.Fatalf("list %+v, want %+v", list, want)
		}
	})

	// BorderRouterRegistryTest.ts:120-137.
	t.Run("creates a trel-only entry without naming fields", func(t *testing.T) {
		t.Parallel()
		r, stub, clk := newTestRegistry(t)
		stub.setAddresses("br.local", "10.0.0.5")
		stub.discover(t, brTrel, txt{"xa": "aabbccddeeff0011", "nn": "Ignored", "tv": "9", "ai": "11"}, "br.local")
		want := Entry{ExtAddress: brXA, HostName: "br.local", Addresses: addrs("10.0.0.5"), TRELPort: 49154, Sources: []Source{SourceTREL}, LastSeen: clk.Now()}
		if e, _ := r.Get(brXA); !reflect.DeepEqual(e, want) {
			t.Fatalf("entry %+v, want %+v", e, want)
		}
	})

	// BorderRouterRegistryTest.ts:228-244.
	t.Run("populates addresses when the target's records arrive later", func(t *testing.T) {
		t.Parallel()
		r, stub, clk := newTestRegistry(t)
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011", "nn": "MyNet"}, "Kuche.local")
		seen := clk.Now()
		if e, _ := r.Get(brXA); e.Addresses != nil {
			t.Fatalf("addresses %v", e.Addresses)
		}
		var got []Event
		r.OnChange(func(ev Event) { got = append(got, ev) })
		clk.StepWall(time.Minute)
		stub.setAddresses("KUCHE.local", "192.168.1.10", "fd00::1").emit()
		e, _ := r.Get(brXA)
		if !slices.Equal(e.Addresses, addrs("192.168.1.10", "fd00::1")) || !e.LastSeen.Equal(seen) {
			t.Fatalf("entry %+v; a target change must not move LastSeen from %v", e, seen)
		}
		if len(got) != 1 || got[0].Kind != EventUpdated || !reflect.DeepEqual(got[0].Entry, e) {
			t.Fatalf("events %+v, want one update", got)
		}
	})

	// BorderRouterRegistryTest.ts:246-262.
	t.Run("replaces addresses when the target changes its records", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		stub.setAddresses("Kuche.local", "192.168.1.10")
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "Kuche.local")
		stub.setAddresses("Kuche.local", "192.168.2.20", "fe80::cafe").emit()
		if e, _ := r.Get(brXA); !slices.Equal(e.Addresses, addrs("192.168.2.20", "fe80::cafe")) {
			t.Fatalf("addresses %v", e.Addresses)
		}
	})

	// BorderRouterRegistryTest.ts:264-285; BorderRouterRegistry.ts:412 for
	// the upsert.
	t.Run("keeps the last-known addresses when the target's records expire", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		stub.setAddresses("Kuche.local", "192.168.1.10", "fd00::1")
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "Kuche.local")
		updates := 0
		r.OnChange(func(Event) { updates++ })
		stub.setAddresses("Kuche.local").emit()
		if updates != 0 {
			t.Fatalf("%d updates for a target without addresses", updates)
		}
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011", "nn": "MyNet"}, "Kuche.local")
		if e, _ := r.Get(brXA); !slices.Equal(e.Addresses, addrs("192.168.1.10", "fd00::1")) {
			t.Fatalf("addresses %v", e.Addresses)
		}
	})

	// BorderRouterRegistryTest.ts:404-428.
	t.Run("releases trel's old target when meshcop states another host", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		a, b := stub.setAddresses("brA.local", "10.0.0.1"), stub.setAddresses("brB.local", "10.0.0.2")
		stub.discover(t, brTrel, txt{"xa": "aabbccddeeff0011"}, "brA.local")
		if len(a.observers) != 1 {
			t.Fatalf("%d observers on trel's target", len(a.observers))
		}
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "brB.local")
		e, _ := r.Get(brXA)
		if len(a.observers) != 0 || len(b.observers) != 1 || e.HostName != "brB.local" || !slices.Equal(e.Addresses, addrs("10.0.0.2")) {
			t.Fatalf("observers %d and %d, entry %+v", len(a.observers), len(b.observers), e)
		}
		stub.gone(brMeshcop)
		if len(b.observers) != 1 {
			t.Fatal("the target went although the repointed trel instance names it")
		}
		stub.gone(brTrel)
		if len(b.observers) != 0 {
			t.Fatal("the target is watched for no instance")
		}
	})

	// BorderRouterRegistryTest.ts:803-879.
	t.Run("parses the versions and the border-agent id", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			txt                     txt
			software, record, agent string
		}{
			{txt: txt{"sv": "1.2.3-build"}, software: "1.2.3-build"},
			{txt: txt{"rv": "1"}, record: "1"},
			{txt: txt{"ai": "112233", "dd": "445566"}, agent: "112233"},
			{txt: txt{"dd": "aabb"}, agent: "AABB"},
			{txt: txt{"ai": "ccdd"}, agent: "CCDD"},
			{txt: txt{"ai": "", "dd": "aabb"}, agent: "AABB"},
		} {
			r, stub, _ := newTestRegistry(t)
			tc.txt["xa"] = "aabbccddeeff0011"
			stub.discover(t, brMeshcop, tc.txt, "")
			if e, _ := r.Get(brXA); e.SoftwareVersion != tc.software || e.RecordVersion != tc.record || e.BorderAgentID != tc.agent {
				t.Errorf("%v: entry %+v", tc.txt, e)
			}
		}
	})

	// BorderRouterRegistry.ts:418-446: a field that is absent, or binary
	// with a wrong length, keeps its last value.
	t.Run("keeps a field an update leaves out or states malformed", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011", "tv": "1.3.0", "sb": "00000180", "at": "0000000000000001", "pt": "12345678"}, "Kuche.local")
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011", "sb": "80", "at": "01", "pt": "1234567890"}, "")
		e, _ := r.Get(brXA)
		if e.ThreadVersion != "1.3.0" || e.StateBitmap != "00000180" || e.ActiveTimestamp != "0000000000000001" || e.PartitionID != "12345678" ||
			e.HostName != "Kuche.local" || e.MeshCoPPort != 49154 {
			t.Fatalf("entry %+v", e)
		}
		if n := len(stub.host("Kuche.local").observers); n != 0 {
			t.Fatalf("%d observers on a target the instance dropped", n)
		}
	})

	// BorderRouterRegistry.ts:335-346: a TREL instance without a valid
	// xa takes its extended address from the instance name.
	t.Run("derives a TREL instance's xa from its name", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		stub.discover(t, brTrel, txt{"xa": "aabb"}, "br.local")
		if _, ok := r.Get(brXA); !ok {
			t.Fatal("no entry from the TREL instance name")
		}
		stub.discover(t, "not-a-mac._trel._udp.local", txt{}, "x.local")
		if len(r.List()) != 1 {
			t.Fatalf("list %+v", r.List())
		}
	})

	// BorderRouterRegistryTest.ts:139-164.
	t.Run("merges meshcop and trel for the same xa", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011", "xp": "1111111111111111", "nn": "MyNet", "vn": "ACME"}, "Kuche.local")
		stub.discover(t, brTrel, txt{"xa": "aabbccddeeff0011", "xp": "1111111111111111"}, "br.local")
		e, _ := r.Get(brXA)
		if e.NetworkName != "MyNet" || e.VendorName != "ACME" || e.HostName != "Kuche.local" || e.MeshCoPPort == 0 || e.TRELPort == 0 || len(r.List()) != 1 {
			t.Fatalf("entry %+v", e)
		}
		if got := r.sourcesOf(brXA); !slices.Equal(got, []Source{SourceMeshCoP, SourceTREL}) {
			t.Fatalf("sources %v", got)
		}
	})

	// BorderRouterRegistryTest.ts:166-185, :430-453.
	t.Run("meshcop wins over trel for xp and the host", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		a, c := stub.setAddresses("brA.local", "10.0.0.1"), stub.setAddresses("brC.local", "10.0.0.3")
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011", "xp": "AAAAAAAAAAAAAAAA", "nn": "MyNet"}, "brA.local")
		stub.discover(t, brTrel, txt{"xa": "aabbccddeeff0011", "xp": "BBBBBBBBBBBBBBBB"}, "brC.local")
		e, _ := r.Get(brXA)
		if e.ExtPanID != "AAAAAAAAAAAAAAAA" || e.HostName != "brA.local" || !slices.Equal(e.Addresses, addrs("10.0.0.1")) {
			t.Fatalf("entry %+v", e)
		}
		if len(a.observers) != 1 || len(c.observers) != 1 {
			t.Fatalf("%d and %d observers, want one each", len(a.observers), len(c.observers))
		}
		c.emit()
		if e, _ := r.Get(brXA); !slices.Equal(e.Addresses, addrs("10.0.0.1")) {
			t.Fatalf("trel's host set the addresses: %v", e.Addresses)
		}
	})

	// BorderRouterRegistryTest.ts:187-226.
	t.Run("retains the entry across single- and full-source loss", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011", "nn": "MyNet"}, "Kuche.local")
		stub.discover(t, brTrel, txt{"xa": "aabbccddeeff0011"}, "br.local")
		stub.gone(brTrel)
		if got := r.sourcesOf(brXA); !slices.Equal(got, []Source{SourceMeshCoP}) {
			t.Fatalf("sources after the trel loss %v", got)
		}
		stub.gone(brMeshcop)
		e, ok := r.Get(brXA)
		if !ok || e.NetworkName != "MyNet" || len(r.sourcesOf(brXA)) != 0 {
			t.Fatalf("stale entry %+v (%v), sources %v", e, ok, r.sourcesOf(brXA))
		}
	})

	// BorderRouterRegistryTest.ts:287-297.
	t.Run("skips an instance without an xa", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		stub.discover(t, brMeshcop, txt{"nn": "OrphanNet"}, "Kuche.local")
		stub.discover(t, "Other._meshcop._udp.local", txt{"xa": "aabbccdd"}, "o.local") // not 8 bytes
		if len(r.List()) != 0 {
			t.Fatalf("list %+v", r.List())
		}
	})

	// BorderRouterRegistryTest.ts:299-336.
	t.Run("evicts the oldest entry past 256", func(t *testing.T) {
		t.Parallel()
		r, stub, clk := newTestRegistry(t)
		for i := range 256 {
			stub.discover(t, makeXA(i)+"._meshcop._udp.local", txt{"xa": makeXA(i)}, fmt.Sprintf("host%d.local", i))
			clk.StepWall(time.Millisecond)
		}
		if n := len(stub.host("host0.local").observers); n != 1 {
			t.Fatalf("%d observers on the first host", n)
		}
		stub.discover(t, makeXA(257)+"._meshcop._udp.local", txt{"xa": makeXA(257)}, "")
		if n := len(r.List()); n != 256 {
			t.Fatalf("%d entries", n)
		}
		if _, ok := r.Get(makeXA(0)); ok {
			t.Fatal("the oldest entry survived")
		}
		if _, ok := r.Get(makeXA(257)); !ok {
			t.Fatal("the new entry is missing")
		}
		if n := len(stub.host("host0.local").observers); n != 0 {
			t.Fatalf("%d observers on the evicted entry's host", n)
		}
		// BorderRouterRegistryTest.ts:345-402: an evicted instance that is
		// discovered again is added again. That a mere change does not add it
		// is this module's own check.
		evicted := makeXA(0) + "._meshcop._udp.local"
		stub.discover(t, evicted, txt{"xa": makeXA(0)}, "")
		if _, ok := r.Get(makeXA(0)); ok {
			t.Fatal("an evicted instance's change re-added it")
		}
		stub.gone(evicted)
		stub.setAddresses("host0-re.local", "10.9.9.9")
		stub.discover(t, evicted, txt{"xa": makeXA(0)}, "host0-re.local")
		if e, _ := r.Get(makeXA(0)); !slices.Equal(e.Addresses, addrs("10.9.9.9")) || len(stub.host("host0-re.local").observers) != 1 {
			t.Fatalf("the rediscovered instance: %+v", e)
		}
	})

	// BorderRouterRegistryTest.ts:602-654 and :685-753.
	t.Run("eviction prefers a stale entry, even a newer one", func(t *testing.T) {
		t.Parallel()
		r, stub, clk := newTestRegistry(t)
		for i := 1; i <= 2; i++ {
			stub.discover(t, makeXA(i)+"._meshcop._udp.local", txt{"xa": makeXA(i)}, "")
			clk.StepWall(time.Millisecond)
		}
		clk.StepWall(time.Second)
		stale := makeXA(100) + "._meshcop._udp.local"
		stub.discover(t, stale, txt{"xa": makeXA(100)}, "")
		stub.gone(stale)
		clk.StepWall(time.Second)
		for i := 200; i < 200+253; i++ {
			stub.discover(t, makeXA(i)+"._meshcop._udp.local", txt{"xa": makeXA(i)}, "")
			clk.StepWall(time.Millisecond)
		}
		stub.discover(t, makeXA(900)+"._meshcop._udp.local", txt{"xa": makeXA(900)}, "")
		if _, ok := r.Get(makeXA(100)); ok {
			t.Fatal("the stale entry survived")
		}
		for _, i := range []int{1, 2, 900} {
			if _, ok := r.Get(makeXA(i)); !ok {
				t.Fatalf("entry %d evicted", i)
			}
		}
	})

	// BorderRouterRegistryTest.ts:539-566, :656-683.
	t.Run("prunes a stale entry 24 h after it was last seen, its LastSeen frozen", func(t *testing.T) {
		t.Parallel()
		r, stub, clk := newTestRegistry(t)
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "")
		seen := clk.Now()
		clk.StepWall(time.Minute)
		stub.gone(brMeshcop)
		if e, _ := r.Get(brXA); !e.LastSeen.Equal(seen) {
			t.Fatalf("LastSeen %v, want %v", e.LastSeen, seen)
		}
		clk.StepWall(StaleRetention - time.Minute) // now: seen + 24 h
		if _, ok := r.Get(brXA); !ok {
			t.Fatal("pruned at the cutoff")
		}
		clk.StepWall(time.Millisecond)
		if _, ok := r.Get(brXA); ok || len(r.List()) != 0 {
			t.Fatal("not pruned past the cutoff")
		}
	})

	// BorderRouterRegistryTest.ts:568-600.
	t.Run("resets the retention clock when a stale entry is rediscovered", func(t *testing.T) {
		t.Parallel()
		r, stub, clk := newTestRegistry(t)
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "")
		stub.gone(brMeshcop)
		staleAt := clk.Now()
		clk.StepWall(12 * time.Hour)
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "")
		if e, _ := r.Get(brXA); !e.LastSeen.Equal(clk.Now()) {
			t.Fatalf("LastSeen %v", e.LastSeen)
		}
		clk.StepWall(12*time.Hour + time.Millisecond)
		if !clk.Now().After(staleAt.Add(StaleRetention)) {
			t.Fatal("the clock is not past the first cutoff")
		}
		if _, ok := r.Get(brXA); !ok {
			t.Fatal("a live entry was pruned")
		}
	})

	// BorderRouterRegistryTest.ts:755-782.
	t.Run("rediscovers a stale entry from the other source", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011", "nn": "MyNet"}, "Kuche.local")
		stub.gone(brMeshcop)
		stub.discover(t, brTrel, txt{"xa": "aabbccddeeff0011"}, "br.local")
		e, _ := r.Get(brXA)
		if e.NetworkName != "MyNet" || !slices.Equal(r.sourcesOf(brXA), []Source{SourceTREL}) {
			t.Fatalf("entry %+v, sources %v", e, r.sourcesOf(brXA))
		}
		// The meshcop instance gone, trel may set the host (`canOverwrite`,
		// BorderRouterRegistry.ts:391-401).
		if e.HostName != "br.local" {
			t.Fatalf("host %q", e.HostName)
		}
	})

	// BorderRouterRegistryTest.ts:515-537, :784-800.
	t.Run("Close clears the registry and stops watching", func(t *testing.T) {
		t.Parallel()
		r, stub, _ := newTestRegistry(t)
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "")
		stub.gone(brMeshcop)
		target := stub.setAddresses("Kuche.local", "192.168.1.10")
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "Kuche.local")
		late := slices.Collect(maps.Values(target.observers))
		r.Close()
		r.Close()
		late[0](discovery.HostState{Host: "Kuche.local", Addresses: target.addresses})
		if !stub.stopped || len(target.observers) != 0 || len(r.List()) != 0 {
			t.Fatal("Close kept the registry")
		}
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "")
		if _, ok := r.Get(brXA); ok {
			t.Fatal("a closed registry took an instance")
		}
	})

	// BorderRouterRegistry.ts:73-77: added, updated, removed.
	t.Run("tells added, updated and removed", func(t *testing.T) {
		t.Parallel()
		r, stub, clk := newTestRegistry(t)
		var got []EventKind
		var listed int
		unsubscribe := r.OnChange(func(e Event) {
			got = append(got, e.Kind)
			listed = len(r.List()) // an observer may read the registry
		})
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "")
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011", "nn": "Net"}, "")
		stub.gone(brMeshcop)
		clk.StepWall(StaleRetention + time.Second)
		r.List()
		want := []EventKind{EventAdded, EventUpdated, EventRemoved}
		if !slices.Equal(got, want) || listed != 0 {
			t.Fatalf("events %v (listed %d), want %v", got, listed, want)
		}
		unsubscribe()
		unsubscribe()
		stub.discover(t, brMeshcop, txt{"xa": "aabbccddeeff0011"}, "")
		if len(got) != 3 {
			t.Fatalf("told after unsubscribing: %v", got)
		}
	})
}
