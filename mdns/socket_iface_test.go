// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"bytes"
	"context"
	"net"
	"os"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func mustCIDR(t *testing.T, s string) *net.IPNet {
	t.Helper()
	ip, n, err := net.ParseCIDR(s)
	if err != nil {
		t.Fatal(err)
	}
	n.IP = ip
	return n
}

// TestInterfaceOfSource pins the receive side of #744, the interface a
// datagram arrived on judged from its source (matter.js
// NodeJsNetwork.getNetInterfaceForRemoteAddress): a zone names the
// interface by name or by decimal index, any other source the first
// interface whose network contains it, and an unmatched source none.
func TestInterfaceOfSource(t *testing.T) {
	table := []ifaceNets{
		{index: 1, name: "Loopback Pseudo-Interface 1", nets: []*net.IPNet{mustCIDR(t, "127.0.0.1/8"), mustCIDR(t, "::1/128")}},
		{index: 7, name: "Ethernet", nets: []*net.IPNet{mustCIDR(t, "192.168.1.20/24"), mustCIDR(t, "fd00:1::20/64"), mustCIDR(t, "fe80::1/64")}},
		{index: 9, name: "Wi-Fi", nets: []*net.IPNet{mustCIDR(t, "10.0.0.5/16"), mustCIDR(t, "fe80::2/64")}},
		// A second interface on Ethernet's subnet: the first in the table wins.
		{index: 12, name: "vEthernet", nets: []*net.IPNet{mustCIDR(t, "192.168.1.30/24")}},
	}
	for _, tc := range []struct {
		name string
		src  *net.UDPAddr
		want int
	}{
		{"nil source", nil, 0},
		{"link-local, zone by name", &net.UDPAddr{IP: net.ParseIP("fe80::abcd"), Zone: "Wi-Fi"}, 9},
		{"link-local, zone by index", &net.UDPAddr{IP: net.ParseIP("fe80::abcd"), Zone: "7"}, 7},
		{"link-local, unknown zone", &net.UDPAddr{IP: net.ParseIP("fe80::abcd"), Zone: "Bluetooth"}, 0},
		{"link-local, unknown index", &net.UDPAddr{IP: net.ParseIP("fe80::abcd"), Zone: "42"}, 0},
		{"link-local without zone: the first interface holding its network", &net.UDPAddr{IP: net.ParseIP("fe80::abcd")}, 7},
		{"IPv4 on Wi-Fi's subnet", &net.UDPAddr{IP: net.IPv4(10, 0, 200, 1)}, 9},
		{"IPv4 on a subnet two interfaces share", &net.UDPAddr{IP: net.IPv4(192, 168, 1, 99)}, 7},
		{"own address, looped back", &net.UDPAddr{IP: net.IPv4(10, 0, 0, 5)}, 9},
		{"ULA on Ethernet's prefix", &net.UDPAddr{IP: net.ParseIP("fd00:1::99")}, 7},
		{"ULA off every prefix", &net.UDPAddr{IP: net.ParseIP("fd00:2::99")}, 0},
		{"IPv4 off every subnet", &net.UDPAddr{IP: net.IPv4(172, 16, 0, 1)}, 0},
		{"loopback", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, 1},
	} {
		if got := interfaceOfSource(tc.src, table); got != tc.want {
			t.Errorf("%s: interfaceOfSource(%v) = %d, want %d", tc.name, tc.src, got, tc.want)
		}
	}
	if got := interfaceOfSource(&net.UDPAddr{IP: net.IPv4(10, 0, 0, 1)}, nil); got != 0 {
		t.Errorf("empty table: %d", got)
	}
}

// TestResponderSocketsAnnounceOnThisHost is #744's measurement: the
// responder opens its sockets, sends one datagram to the mDNS group on
// every link it lists, and receives its own copy (IP_MULTICAST_LOOP) on
// the link it went out on. On Windows — whose x/net applies no control
// message, so the sockets did not open before #744 — every step must
// succeed; elsewhere a host without multicast skips. It proves the
// sockets open, the per-interface send is accepted, and the receiving
// interface is named — not which NIC a datagram physically left on,
// which only a capture shows.
func TestResponderSocketsAnnounceOnThisHost(t *testing.T) {
	if testing.Short() {
		t.Skip("live multicast test: skipped under -short")
	}
	unavailable := t.Skipf
	if runtime.GOOS == "windows" {
		unavailable = t.Fatalf
	}
	q := new(dns.Msg)
	q.SetQuestion("_gofabric744-"+strconv.Itoa(os.Getpid())+"._udp.local.", dns.TypePTR)
	q.Id = 0
	payload, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}
	type arrival struct {
		ifIndex int
		src     *net.UDPAddr
	}
	got := make(chan arrival, 64)
	r := NewResponder()
	s, err := openSockets(DefaultInterfaceFilter, r.logger(), &r.clock, func(b []byte, ifIndex int, src *net.UDPAddr) {
		if bytes.Equal(b, payload) {
			select {
			case got <- arrival{ifIndex, src}:
			default:
			}
		}
	})
	if err != nil {
		unavailable("the responder opened no socket: %v", err)
		return
	}
	t.Cleanup(func() { _ = s.close() })
	t.Logf("sockets: ipv4 %v (joined %v), ipv6 %v (joined %v)", s.pc4 != nil, s.joined4, s.pc6 != nil, s.joined6)

	announce := func() map[int]string {
		sent := map[int]string{}
		for _, l := range s.links() {
			rc, err := s.multicast(payload, l)
			if rc == ReachAll || rc == ReachSome {
				sent[l.index] = l.name
			}
			if err != nil {
				t.Logf("link %d (%s): reach %s: %v", l.index, l.name, rc, err)
			}
		}
		return sent
	}
	sent := announce()
	if len(sent) == 0 {
		unavailable("no link took the announcement")
		return
	}
	t.Logf("announced on %v", sent)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case a := <-got:
			if _, ok := sent[a.ifIndex]; !ok {
				t.Fatalf("own announcement from %v received on interface %d, not one it was sent on (%v)", a.src, a.ifIndex, sent)
			}
			t.Logf("own announcement from %v received on interface %d (%s)", a.src, a.ifIndex, sent[a.ifIndex])
			// Off Windows the kernel named the interface (IP_PKTINFO);
			// the Windows rule, judged from the source alone, must agree.
			if derived := interfaceOfSource(a.src, hostIfaceTable(t)); derived != a.ifIndex {
				t.Errorf("source %v: judged interface %d, received on %d", a.src, derived, a.ifIndex)
			}
			return
		case <-tick.C:
			announce()
		case <-ctx.Done():
			unavailable("own announcement not received within 5 s on any of %v", sent)
			return
		}
	}
}

// hostIfaceTable is the host's interface table in the shape
// interfaceOfSource reads.
func hostIfaceTable(t *testing.T) []ifaceNets {
	t.Helper()
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	table := make([]ifaceNets, 0, len(ifaces))
	for _, ifi := range ifaces {
		e := ifaceNets{index: ifi.Index, name: ifi.Name}
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				e.nets = append(e.nets, ipn)
			}
		}
		table = append(table, e)
	}
	return table
}
