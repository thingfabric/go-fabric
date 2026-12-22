// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/mdns"
)

const (
	eType = "_esphomelib._tcp.local"
	eInst = "kitchen-proxy." + eType
	eHost = "kitchen-proxy.local"
)

type browseResult struct {
	instances []Instance
	err       error
}

func startBrowse(ctx context.Context, n *Names, st string) <-chan browseResult {
	done := make(chan browseResult, 1)
	go func() {
		in, err := n.Browse(ctx, st)
		done <- browseResult{in, err}
	}()
	return done
}

func TestBrowse_FindsAForeignServiceType(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := startBrowse(ctx, n, eType+".")
	waitFor(t, func() bool { return asked(t, conn, eType, mdns.DNSTypePTR) })
	inject(t, conn, 0,
		[]dns.RR{ptrRR(eType, eInst, 4500)},
		srvRR(eInst, eHost, 6053, 120, true),
		txtRR(eInst, 4500, true, "mac=aabbccddeeff", "version=2026.10.0", "api_encryption=Noise_NNpsk0_25519_ChaChaPoly_SHA256"),
		aRR(eHost, "192.0.2.20", 120, true),
		// An unrelated service in the same packet stays out of the cache.
		srvRR("printer._ipp._tcp.local", "printer.local", 631, 120, true),
	)
	waitFor(t, func() bool { return n.Has(eInst) })
	cancel()
	r := <-done
	if r.err != nil || len(r.instances) != 1 {
		t.Fatalf("browse = %+v", r)
	}
	in := r.instances[0]
	if in.Name != "kitchen-proxy" || in.QName != eInst {
		t.Fatalf("instance = %+v", in)
	}
	if got := addrStrings(in.Addresses); !equalStrings(got, []string{"192.0.2.20:6053"}) {
		t.Fatalf("addresses = %v", got)
	}
	if mac, _ := in.Parameters.Get("mac"); mac != "aabbccddeeff" {
		t.Fatalf("mac = %q", mac)
	}
	if n.Has("printer._ipp._tcp.local") {
		t.Fatal("a record of another service type must not enter the cache")
	}
}

func TestBrowse_AsksForWhatAnInstanceLacks(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := startBrowse(ctx, n, eType)
	waitFor(t, func() bool { return asked(t, conn, eType, mdns.DNSTypePTR) })
	inject(t, conn, 0, []dns.RR{ptrRR(eType, eInst, 4500)})
	waitFor(t, func() bool { return asked(t, conn, eInst, mdns.DNSTypeSRV) && asked(t, conn, eInst, mdns.DNSTypeTXT) })
	inject(t, conn, 0, []dns.RR{srvRR(eInst, eHost, 6053, 120, true), txtRR(eInst, 4500, true, "mac=aabbccddeeff")})
	waitFor(t, func() bool { return asked(t, conn, eHost, mdns.DNSTypeA) && asked(t, conn, eHost, mdns.DNSTypeAAAA) })
	inject(t, conn, 7, []dns.RR{aaaaRR(eHost, "fe80::20", 120, true)})
	waitFor(t, func() bool {
		var ok bool
		onLoop(t, n, func() { ok = n.has(eHost) && n.get(eHost).isDiscovered() })
		return ok
	})
	cancel()
	r := <-done
	if r.err != nil || len(r.instances) != 1 {
		t.Fatalf("browse = %+v", r)
	}
	if got := addrStrings(r.instances[0].Addresses); !equalStrings(got, []string{"[fe80::20%eth7]:6053"}) {
		t.Fatalf("addresses = %v", got)
	}
}

func TestBrowse_CachedInstancesAndWithdrawals(t *testing.T) {
	t.Parallel()
	n, conn, clk := testNames(t)
	other := "hall-proxy." + eType
	ctx, cancel := context.WithCancel(t.Context())
	done := startBrowse(ctx, n, eType)
	waitFor(t, func() bool { return asked(t, conn, eType, mdns.DNSTypePTR) })
	inject(t, conn, 0,
		[]dns.RR{ptrRR(eType, eInst, 4500), ptrRR(eType, other, 4500)},
		srvRR(eInst, eHost, 6053, 120, true), aRR(eHost, "192.0.2.20", 120, true),
		// hall-proxy's SRV target never resolves: it is not returned.
		srvRR(other, "hall-proxy.local", 6053, 120, true),
	)
	waitFor(t, func() bool { return n.Has(eInst) && n.Has(other) })
	cancel()
	if r := <-done; r.err != nil || len(r.instances) != 1 || r.instances[0].Name != "kitchen-proxy" {
		t.Fatalf("first browse = %+v", r)
	}

	// A second browse counts the cached instance at once.
	conn.reset()
	ctx2, cancel2 := context.WithCancel(t.Context())
	done = startBrowse(ctx2, n, eType)
	waitFor(t, func() bool { return asked(t, conn, eType, mdns.DNSTypePTR) })
	cancel2()
	if r := <-done; r.err != nil || len(r.instances) != 1 {
		t.Fatalf("second browse = %+v", r)
	}

	// A goodbye for the PTR withdraws the instance once it takes effect.
	// The wait is for the goodbye's own effect — the PTR retired to the
	// eviction delay — not for a non-empty expiry set: every installed
	// record is in that set (name.go installRecord), so the clock could
	// move before the goodbye was read and its eviction timer armed after.
	conn.reset()
	ctx3, cancel3 := context.WithCancel(t.Context())
	defer cancel3()
	done = startBrowse(ctx3, n, eType)
	waitFor(t, func() bool { return asked(t, conn, eType, mdns.DNSTypePTR) })
	inject(t, conn, 0, []dns.RR{ptrRR(eType, eInst, 0)})
	waitFor(t, func() bool {
		var retired bool
		onLoop(t, n, func() {
			nm := n.maybeGet(eType)
			if nm == nil {
				return
			}
			for _, r := range nm.records.values() {
				if r.Type == mdns.DNSTypePTR && strings.EqualFold(strings.TrimSuffix(r.PTR, "."), eInst) && r.TTL == DefaultEvictionDelay {
					retired = true
				}
			}
		})
		return retired
	})
	clk.advance(n, DefaultEvictionDelay)
	cancel3()
	if r := <-done; r.err != nil || len(r.instances) != 0 {
		t.Fatalf("browse after the goodbye = %+v", r)
	}
}

func TestBrowse_Refusals(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	if _, err := n.Browse(t.Context(), " "); !errors.Is(err, errServiceType) {
		t.Fatalf("empty type = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := startBrowse(ctx, n, eType)
	_ = n.Close()
	if r := <-done; !errors.Is(r.err, ErrClosed) {
		t.Fatalf("closed cache = %+v", r)
	}
}

// TestBrowse_TracksOnlyAdvertisedInstances: a browse follows an instance
// while the type's PTR names it; once the PTR goes — evicted from the
// cache by a flood of others — the instance and its SRV targets are
// dropped, so a browse holds no more than the cache does (review II,
// R2-P6-bound-2151).
func TestBrowse_TracksOnlyAdvertisedInstances(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	b := &browse{n: n, st: eType, instances: newOmap[string, *browsed](), hosts: map[string]bool{}}
	onLoop(t, n, b.start)
	defer onLoop(t, n, b.stop)
	const packets, perPacket = 200, 100
	for p := range packets {
		answers := make([]dns.RR, 0, perPacket)
		extra := make([]dns.RR, 0, perPacket)
		for i := range perPacket {
			inst := fmt.Sprintf("i%d-%d.%s", p, i, eType)
			answers = append(answers, ptrRR(eType, inst, 4500))
			extra = append(extra, srvRR(inst, fmt.Sprintf("h%d-%d.local", p, i), 6053, 120, false))
		}
		deliver(t, n, 0, answers, extra...)
	}
	var tracked, hosts, ptrs int
	onLoop(t, n, func() {
		tracked, hosts = b.instances.len(), len(b.hosts)
		for _, r := range b.ptr.records.values() {
			if r.Type == mdns.DNSTypePTR {
				ptrs++
			}
		}
	})
	if tracked > ptrs || tracked > maxCachedRecords {
		t.Fatalf("the browse tracks %d instances, the type's PTR names %d (cache bound %d)", tracked, ptrs, maxCachedRecords)
	}
	if hosts > tracked {
		t.Fatalf("the browse remembers %d SRV targets for %d tracked instances", hosts, tracked)
	}
}
