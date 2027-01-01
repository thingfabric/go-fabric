// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"context"
	"net"
	"testing"
	"testing/synctest"
)

// TestQuerierTakesMessagesOfItsLinks: a message is taken when its source is on
// a link of the host, whichever of its interfaces that is, or is a unique local
// address with fd; an interface the socket did not report keeps none out.
// Mirrors matter.js packages/nodejs/src/net/NodeJsNetwork.ts:144-166 at
// 2fc8945be (getNetInterfaceForRemoteAddress).
func TestQuerierTakesMessagesOfItsLinks(t *testing.T) {
	t.Parallel()
	table := []ifaceNets{
		{index: 1, name: "lo", nets: []*net.IPNet{mustCIDR(t, "127.0.0.1/8")}},
		{index: 7, name: "eth0", nets: []*net.IPNet{mustCIDR(t, "192.0.2.20/24"), mustCIDR(t, "2001:db8::20/64")}},
		{index: 9, name: "docker0", nets: []*net.IPNet{mustCIDR(t, "172.17.0.1/16")}},
	}
	for _, c := range []struct {
		name    string
		ip      string
		zone    string
		ifIndex int
		taken   bool
	}{
		{"on the interface it arrived on", "192.0.2.9", "", 7, true},
		{"on another interface of the host", "192.0.2.9", "", 9, true},
		{"on an interface not known", "192.0.2.9", "", 0, true},
		{"a container's", "172.17.0.5", "", 9, true},
		{"the host itself", "127.0.0.1", "", 1, true},
		{"IPv6 on a prefix", "2001:db8::9", "", 7, true},
		{"IPv6 link-local", "fe80::9", "eth0", 7, true},
		{"unique local with fd, of no prefix here", "fd00:1::9", "", 7, true},
		{"unique local with fc, of no prefix here", "fc00:1::9", "", 7, false},
		{"IPv4 of another network", "198.51.100.7", "", 7, false},
		{"IPv6 of another network", "2001:db8:1::9", "", 7, false},
		{"IPv4 link-local without one here", "169.254.1.1", "", 7, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				q := newMulticastQueryConn(nil, discardLog)
				atHome(q.wire, table...)
				ctx, cancel := context.WithCancel(t.Context())
				go q.wire.serve(ctx, "v4", scripted(ctx, []step{{msg: "answer", ifIndex: c.ifIndex, src: &net.UDPAddr{IP: net.ParseIP(c.ip), Port: 5353, Zone: c.zone}}}))
				synctest.Wait()
				cancel()
				if got := len(q.out) == 1; got != c.taken {
					t.Fatalf("taken = %v, want %v", got, c.taken)
				}
				if c.taken {
					if r := <-q.out; string(r.Msg) != "answer" || r.IfIndex != c.ifIndex {
						t.Fatalf("took %q of interface %d, want answer of %d", r.Msg, r.IfIndex, c.ifIndex)
					}
				}
			})
		})
	}
}
