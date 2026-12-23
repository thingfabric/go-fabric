// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/mdns"
)

// newWindowTXT is the TXT record a node that keeps its instance name
// announces for a new commissioning window under discriminator d.
func newWindowTXT(d string) []string {
	return []string{"D=" + d, "CM=1", "VP=65521+32769", "DT=257", "DN=Lamp", "SII=500", "SAI=300", "PH=33"}
}

// A cached instance whose TXT record changes its discriminator is found
// by the new discriminator within the same search, and a search that
// already received the instance is not handed it again (go-fabric#669;
// ahead of matter.js, by_design BD-Matter-ScannerFollowsTXT).
func TestScanner_CachedInstanceFollowsChangedTXT(t *testing.T) {
	t.Parallel()
	n, conn, clk := testNames(t)
	s := NewScanner(n)
	defer s.Close()
	answers, extra := announce(cInst, cHost, "3840", "1", "192.0.2.10")
	inject(t, conn, 0, answers, extra...)
	waitFor(t, func() bool { return len(s.Discovered(ByLongDiscriminator(3840))) == 1 })

	// A search that matches the old and the new record gets the instance
	// once, from the cache (3840 and 3841 share the short discriminator 15).
	shortCtx, shortCancel := context.WithCancel(t.Context())
	defer shortCancel()
	var short collector
	shortDone := make(chan []Device, 1)
	go func() {
		d, _ := s.FindCommissionable(shortCtx, ByShortDiscriminator(15), short.add)
		shortDone <- d
	}()
	waitFor(t, func() bool { return short.len() == 1 })

	// A search for the new window's discriminator, started before the node
	// announces it: the scanner is seeded with the old record.
	longCtx, longCancel := context.WithCancel(t.Context())
	defer longCancel()
	var long collector
	longDone := make(chan []Device, 1)
	go func() {
		d, _ := s.FindCommissionable(longCtx, ByLongDiscriminator(3841), long.add)
		longDone <- d
	}()
	waitFor(t, func() bool { return asked(t, conn, "_L3841._sub._matterc._udp.local", mdns.DNSTypePTR) })
	if long.len() != 0 {
		t.Fatal("the old record must not match the new discriminator")
	}

	// The node opens a new window under the same instance name, later.
	clk.advance(n, time.Second)
	inject(t, conn, 0, nil, txtRR(cQ, 4500, true, newWindowTXT("3841")...))
	waitFor(t, func() bool { return long.len() == 1 })
	// The superseded record expires (cache flush, one second's grace).
	clk.advance(n, 2*time.Second)
	inTurn(t, n, func() {})

	longCancel()
	if got := <-longDone; len(got) != 1 || got[0].InstanceID != cInst || got[0].D != 3841 || len(got[0].Addresses) == 0 {
		t.Fatalf("long search = %+v", got)
	}
	shortCancel()
	if got := <-shortDone; len(got) != 1 || got[0].D != 3840 {
		t.Fatalf("short search = %+v, want the instance once, as first seen", got)
	}
	if len(s.Discovered(ByLongDiscriminator(3841))) != 1 || len(s.Discovered(ByLongDiscriminator(3840))) != 0 {
		t.Fatal("the cached device must carry the new discriminator")
	}
}

// A TXT record that no longer yields a commissionable device leaves the
// cached device as it was: after a valid change to D=3841, an invalid
// record keeps the device at 3841, not at the first-seen 3840 (so the test
// fails on a scanner that does not follow a valid change).
func TestScanner_CachedInstanceKeptOnInvalidTXT(t *testing.T) {
	t.Parallel()
	n, conn, clk := testNames(t)
	s := NewScanner(n)
	defer s.Close()
	answers, extra := announce(cInst, cHost, "3840", "1", "192.0.2.10")
	inject(t, conn, 0, answers, extra...)
	waitFor(t, func() bool { return len(s.Discovered(ByLongDiscriminator(3840))) == 1 })

	// A valid change first: the cached device follows it.
	clk.advance(n, time.Second)
	inject(t, conn, 0, nil, txtRR(cQ, 4500, true, newWindowTXT("3841")...))
	waitFor(t, func() bool { return len(s.Discovered(ByLongDiscriminator(3841))) == 1 })
	clk.advance(n, 2*time.Second)
	inTurn(t, n, func() {})

	clk.advance(n, time.Second)
	inject(t, conn, 0, nil, txtRR(cQ, 4500, true, newWindowTXT("0abc")...))
	waitFor(t, func() bool {
		var ok bool
		inTurn(t, n, func() {
			if nm := n.maybeGet(cQ); nm != nil {
				d, _ := nm.parameters().Get("D")
				ok = d == "0abc"
			}
		})
		return ok
	})
	// The superseded valid record expires; only the invalid one is left.
	clk.advance(n, 2*time.Second)
	inTurn(t, n, func() {})

	got := s.Discovered(AnyCommissionable())
	if len(got) != 1 || got[0].D != 3841 || got[0].CM != 1 {
		t.Fatalf("discovered = %+v, want the cached device at the valid D=3841", got)
	}
}
