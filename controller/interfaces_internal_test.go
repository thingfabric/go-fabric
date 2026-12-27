// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"net/netip"
	"testing"

	"thingfabric.dev/go-fabric/client/discovery"
)

// TestNoneDialable: only a device whose every address the interfaces rule out
// is refused; without an address, and without interfaces, none is.
func TestNoneDialable(t *testing.T) {
	t.Parallel()
	addrs := func(ips ...string) []discovery.Address {
		out := make([]discovery.Address, 0, len(ips))
		for _, ip := range ips {
			out = append(out, discovery.Address{IP: netip.MustParseAddr(ip)})
		}
		return out
	}
	for _, tc := range []struct {
		name       string
		interfaces []string
		addrs      []discovery.Address
		want       bool
	}{
		{"no interfaces, no address", nil, nil, false},
		{"no interfaces", nil, addrs("fe80::1%other0"), false},
		{"no address", []string{"named0"}, nil, false},
		{"another interface", []string{"named0"}, addrs("fe80::1%other0"), true},
		{"one of them reachable", []string{"named0"}, addrs("fe80::1%other0", "fd00::1"), false},
	} {
		if got := noneDialable(tc.interfaces, tc.addrs); got != tc.want {
			t.Errorf("%s: noneDialable = %t, want %t", tc.name, got, tc.want)
		}
	}
}
