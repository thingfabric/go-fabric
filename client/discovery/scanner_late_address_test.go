// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/mdns"
)

// A device handed out with its first address alone is asked for the others,
// and they reach the stream when they come (go-fabric#888; ahead of matter.js,
// by_design BD-Matter-Commissioner-LateAddresses).
func TestScanner_AddressChangesOfACachedDevice(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	s := NewScanner(n)
	defer s.Close()
	answers, extra := announce(cInst, cHost, "3840", "1", "192.0.2.10")
	inject(t, conn, 0, answers, extra...)
	waitFor(t, func() bool { return len(s.Discovered(ByLongDiscriminator(3840))) == 1 })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	changes := s.AddressChanges(ctx, cInst)
	next := func(want string) {
		t.Helper()
		select {
		case c, ok := <-changes:
			if !ok || c.Kind != AddressAdded || c.Address.IP.String() != want || c.Address.Port != 5540 {
				t.Fatalf("change %+v (open %t), want %s added", c, ok, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no change, want %s added", want)
		}
	}
	next("192.0.2.10")
	waitFor(t, func() bool { return asked(t, conn, cHost, mdns.DNSTypeAAAA) })
	inject(t, conn, 0, nil, aaaaRR(cHost, "fd00::10", 120, false))
	next("fd00::10")

	cancel()
	for range changes { //nolint:revive // drained until it closes
	}
	waitFor(t, func() bool {
		var asking int
		inTurn(t, n, func() { asking = len(n.solicitor.discovering) })
		return asking == 0
	})
}

// A device the scanner does not have has no stream.
func TestScanner_AddressChangesOfAnUnknownDevice(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	s := NewScanner(n)
	defer s.Close()
	if c, ok := <-s.AddressChanges(t.Context(), cInst); ok {
		t.Fatalf("change %+v of a device nobody announced", c)
	}
}
