// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package udp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/ipv6"
)

func TestJoinGroupRejectsNonMulticastAndClosedListeners(t *testing.T) {
	l, err := New(Config{LocalAddr: "[::]:0"})
	if err != nil {
		t.Skipf("no IPv6 socket here: %v", err)
	}
	for _, ip := range []net.IP{net.ParseIP("192.0.2.1"), net.ParseIP("2001:db8::1"), net.ParseIP("224.0.0.251"), nil} {
		if err := l.JoinGroup(ip); err == nil {
			t.Errorf("JoinGroup(%v) succeeded", ip)
		}
	}
	_ = l.Close()
	if err := l.LeaveGroup(net.ParseIP("ff35:40:fd00::f:ab00:101")); !errors.Is(err, ErrListenerClosed) {
		t.Fatalf("LeaveGroup on a closed listener: %v", err)
	}
}

// TestJoinGroupWithoutInterfaces pins the failure the bridge retries on:
// when no interface accepts the membership, JoinGroup says so.
func TestJoinGroupWithoutInterfaces(t *testing.T) {
	l, err := New(Config{LocalAddr: "[::]:0"})
	if err != nil {
		t.Skipf("no IPv6 socket here: %v", err)
	}
	defer func() { _ = l.Close() }()
	saved := multicastInterfaces
	multicastInterfaces = func() []net.Interface { return nil }
	defer func() { multicastInterfaces = saved }()
	if err := l.JoinGroup(net.ParseIP("ff35:40:fd00::f:ab00:101")); !errors.Is(err, ErrNoMulticastInterface) {
		t.Fatalf("JoinGroup without interfaces: %v", err)
	}
	multicastInterfaces = func() []net.Interface { return []net.Interface{{Index: 999999, Name: "nope"}} }
	if err := l.JoinGroup(net.ParseIP("ff35:40:fd00::f:ab00:101")); !errors.Is(err, ErrNoMulticastInterface) {
		t.Fatalf("JoinGroup on a missing interface: %v", err)
	}
}

// TestJoinAndLeaveGroupOnLiveInterfaces joins a site-scoped Matter group
// address on whatever multicast interfaces the host has.
func TestJoinAndLeaveGroupOnLiveInterfaces(t *testing.T) {
	l, err := New(Config{LocalAddr: "[::]:0"})
	if err != nil {
		t.Skipf("no IPv6 socket here: %v", err)
	}
	defer func() { _ = l.Close() }()
	group := net.ParseIP("ff35:40:fd00::f:ab00:101")
	if err := l.JoinGroup(group); err != nil {
		t.Skipf("host has no interface that joins IPv6 multicast: %v", err)
	}
	if err := l.LeaveGroup(group); err != nil {
		t.Fatalf("LeaveGroup after a successful JoinGroup: %v", err)
	}
}

func TestSendMulticastRefusals(t *testing.T) {
	l, err := New(Config{LocalAddr: "[::]:0"})
	if err != nil {
		t.Skipf("no IPv6 socket here: %v", err)
	}
	group := net.ParseIP("ff35:40:fd00::f:ab00:101")
	for _, ip := range []net.IP{net.ParseIP("192.0.2.1"), net.ParseIP("2001:db8::1"), net.ParseIP("224.0.0.251"), nil} {
		if err := l.SendMulticast(ip, 5540, []byte{1}); err == nil {
			t.Errorf("SendMulticast(%v) succeeded", ip)
		}
	}
	if err := l.SendMulticast(group, 5540, make([]byte, MaxDatagramSize+1)); !errors.Is(err, ErrPayloadTooLarge) {
		t.Errorf("oversized: %v", err)
	}
	saved := multicastInterfaces
	defer func() { multicastInterfaces = saved }()
	multicastInterfaces = func() []net.Interface { return nil }
	if err := l.SendMulticast(group, 5540, []byte{1}); !errors.Is(err, ErrNoMulticastInterface) {
		t.Errorf("no interfaces: %v", err)
	}
	multicastInterfaces = func() []net.Interface { return []net.Interface{{Index: 999999, Name: "nope"}} }
	if err := l.SendMulticast(group, 5540, []byte{1}); !errors.Is(err, ErrNoMulticastInterface) {
		t.Errorf("a missing interface: %v", err)
	}
	_ = l.Close()
	if err := l.SendMulticast(group, 5540, []byte{1}); !errors.Is(err, ErrListenerClosed) {
		t.Errorf("closed: %v", err)
	}
}

// TestSendMulticastReachesAJoinedListener sends to a group a second socket
// joined, on the host's real interfaces (multicast loopback delivers it
// back to this host). Skipped on a host without an interface that joins
// IPv6 multicast or loops it back.
func TestSendMulticastReachesAJoinedListener(t *testing.T) {
	rx, err := New(Config{LocalAddr: "[::]:0"})
	if err != nil {
		t.Skipf("no IPv6 socket here: %v", err)
	}
	defer func() { _ = rx.Close() }()
	tx, err := New(Config{LocalAddr: "[::]:0"})
	if err != nil {
		t.Skipf("no IPv6 socket here: %v", err)
	}
	defer func() { _ = tx.Close() }()
	group := net.ParseIP("ff05::f00d:5ea1")
	if err := rx.JoinGroup(group); err != nil {
		t.Skipf("host has no interface that joins IPv6 multicast: %v", err)
	}
	got := make(chan []byte, 16)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = rx.Serve(ctx, func(buf []byte, _ *net.UDPAddr) { got <- append([]byte(nil), buf...) })
	}()
	want := []byte("group datagram")
	if err := tx.SendMulticast(group, rx.LocalAddr().Port, want); err != nil {
		t.Skipf("host sends no IPv6 multicast: %v", err)
	}
	select {
	case b := <-got:
		if !bytes.Equal(b, want) {
			t.Fatalf("received % X", b)
		}
	case <-time.After(3 * time.Second):
		t.Skip("multicast loopback delivered nothing on this host")
	}
}

// memberConn is an in-memory socket with its own membership model, as
// fabrictest's network socket is: it records joins and leaves and fails
// the joins err names.
type memberConn struct {
	joined []string
	left   []string
	sent   []string
	err    error
	closed chan struct{}
}

func (c *memberConn) ReadFromUDP([]byte) (int, *net.UDPAddr, error) {
	<-c.closed
	return 0, nil, net.ErrClosed
}
func (*memberConn) WriteToUDP(b []byte, _ *net.UDPAddr) (int, error) { return len(b), nil }
func (*memberConn) LocalAddr() net.Addr                              { return &net.UDPAddr{IP: net.IPv6loopback, Port: MatterPort} }
func (c *memberConn) Close() error                                   { close(c.closed); return nil }

func (c *memberConn) JoinGroup(group net.IP) error {
	if c.err != nil {
		return c.err
	}
	c.joined = append(c.joined, group.String())
	return nil
}

func (c *memberConn) LeaveGroup(group net.IP) error {
	c.left = append(c.left, group.String())
	return nil
}

func (c *memberConn) SendMulticast(group net.IP, port int, payload []byte) error {
	if c.err != nil {
		return c.err
	}
	c.sent = append(c.sent, fmt.Sprintf("[%s]:%d %x", group, port, payload))
	return nil
}

// TestMembershipDelegatesToTheSocketModel pins the seam fabrictest's
// multicast model rests on: a socket that is no kernel socket but carries
// JoinGroup/LeaveGroup holds the membership itself — the address checks
// and the closed check still come first, and its error is the listener's.
func TestMembershipDelegatesToTheSocketModel(t *testing.T) {
	c := &memberConn{closed: make(chan struct{})}
	l := NewFromConn(c)
	group := net.ParseIP("ff05::fa")
	if err := l.JoinGroup(group); err != nil {
		t.Fatalf("JoinGroup: %v", err)
	}
	if err := l.LeaveGroup(group); err != nil {
		t.Fatalf("LeaveGroup: %v", err)
	}
	if len(c.joined) != 1 || c.joined[0] != "ff05::fa" || len(c.left) != 1 || c.left[0] != "ff05::fa" {
		t.Fatalf("socket saw joins %v, leaves %v", c.joined, c.left)
	}
	if err := l.JoinGroup(net.ParseIP("2001:db8::1")); err == nil || len(c.joined) != 1 {
		t.Errorf("a unicast address reached the socket model: %v, joins %v", err, c.joined)
	}
	c.err = errors.New("simulated join failure")
	if err := l.JoinGroup(group); !errors.Is(err, c.err) {
		t.Errorf("JoinGroup error %v, want the socket model's", err)
	}
	_ = l.Close()
	if err := l.JoinGroup(group); !errors.Is(err, ErrListenerClosed) {
		t.Errorf("JoinGroup after Close: %v, want ErrListenerClosed", err)
	}
}

// TestSendMulticastDelegatesToTheSocketModel pins the send half of the
// seam: a socket that carries its own multicast model takes the datagram
// (fabrictest's network then delivers it to every host holding the
// group, matter.js MockUdpSocket.send) — after the listener's own checks
// of the address, the size and Close, and with its error returned as the
// listener's.
func TestSendMulticastDelegatesToTheSocketModel(t *testing.T) {
	c := &memberConn{closed: make(chan struct{})}
	l := NewFromConn(c)
	group := net.ParseIP("ff35:40:fd00::f:ab00:101")
	if err := l.SendMulticast(group, MatterPort, []byte{1, 2}); err != nil {
		t.Fatalf("SendMulticast: %v", err)
	}
	if want := []string{"[ff35:40:fd00::f:ab00:101]:5540 0102"}; !slices.Equal(c.sent, want) {
		t.Fatalf("socket saw sends %v, want %v", c.sent, want)
	}
	if err := l.SendMulticast(net.ParseIP("2001:db8::1"), MatterPort, []byte{1}); err == nil || len(c.sent) != 1 {
		t.Errorf("a unicast address reached the socket model: %v, sends %v", err, c.sent)
	}
	if err := l.SendMulticast(group, MatterPort, make([]byte, MaxDatagramSize+1)); !errors.Is(err, ErrPayloadTooLarge) || len(c.sent) != 1 {
		t.Errorf("an oversized datagram: %v, sends %v", err, c.sent)
	}
	c.err = errors.New("simulated send failure")
	if err := l.SendMulticast(group, MatterPort, []byte{1}); !errors.Is(err, c.err) {
		t.Errorf("SendMulticast error %v, want the socket model's", err)
	}
	c.err = nil
	_ = l.Close()
	if err := l.SendMulticast(group, MatterPort, []byte{1}); !errors.Is(err, ErrListenerClosed) || len(c.sent) != 1 {
		t.Errorf("SendMulticast after Close: %v, sends %v", err, c.sent)
	}
}

// TestGroupInterfaces: a listener held to interfaces sends to a group, and
// joins it, on those alone, each while it is up; one that is held to none
// uses every one. A name the host does not have fails New.
func TestGroupInterfaces(t *testing.T) {
	saved := multicastInterfaces
	defer func() { multicastInterfaces = saved }()
	up := []net.Interface{{Index: 2, Name: "eth0"}, {Index: 3, Name: "eth1"}, {Index: 4, Name: "eth2"}}
	multicastInterfaces = func() []net.Interface { return up }
	names := func(l *Listener) (out []string) {
		for _, ifi := range l.groupInterfaces() {
			out = append(out, ifi.Name)
		}
		return out
	}
	if got := names(&Listener{}); !slices.Equal(got, []string{"eth0", "eth1", "eth2"}) {
		t.Errorf("held to none: %v", got)
	}
	held := &Listener{interfaces: &[]string{"eth2", "eth0"}}
	if got := names(held); !slices.Equal(got, []string{"eth0", "eth2"}) {
		t.Errorf("held to eth0 and eth2: %v", got)
	}
	up = up[:2]
	if got := names(held); !slices.Equal(got, []string{"eth0"}) {
		t.Errorf("held to eth0 and eth2, eth2 down: %v", got)
	}
	if _, err := New(Config{LocalAddr: "[::1]:0", Interfaces: []string{"gofabric-none0"}}); err == nil || !strings.Contains(err.Error(), "gofabric-none0") {
		t.Errorf("an unknown interface: %v", err)
	}
	host, err := net.Interfaces()
	if err != nil || len(host) == 0 {
		t.Fatalf("the host's interfaces: %v, %v", host, err)
	}
	given := []string{host[0].Name}
	l, err := New(Config{LocalAddr: "[::1]:0", Interfaces: given})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	given[0] = "changed"
	if l.interfaces == nil || !slices.Equal(*l.interfaces, []string{host[0].Name}) {
		t.Errorf("held to %v, want a copy of the names New was given", l.interfaces)
	}
}

// TestNewRefusesAnAddress: an address that does not parse, and one that is
// taken, fail New.
func TestNewRefusesAnAddress(t *testing.T) {
	t.Parallel()
	if _, err := New(Config{LocalAddr: "[::1]:none"}); err == nil {
		t.Error("a port that is no number is taken")
	}
	l, err := New(Config{LocalAddr: "[::1]:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if _, err := New(Config{LocalAddr: l.LocalAddr().String()}); err == nil {
		t.Errorf("%v is bound twice", l.LocalAddr())
	}
}

// TestSendMulticastOnNamedInterfaces: of the host's interfaces a group
// message leaves on each named one and on no other.
func TestSendMulticastOnNamedInterfaces(t *testing.T) {
	var usable []net.Interface
	for _, ifi := range multicastInterfaces() {
		addrs, _ := ifi.Addrs()
		if ifi.Flags&net.FlagLoopback == 0 && slices.ContainsFunc(addrs, func(a net.Addr) bool {
			n, ok := a.(*net.IPNet)
			return ok && n.IP.To4() == nil
		}) {
			usable = append(usable, ifi)
		}
	}
	if len(usable) < 3 {
		t.Skipf("the host has %d multicast interfaces with an IPv6 address, the test needs three", len(usable))
	}
	rx, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6unspecified})
	if err != nil {
		t.Skipf("no IPv6 socket here: %v", err)
	}
	defer func() { _ = rx.Close() }()
	pc := ipv6.NewPacketConn(rx)
	if err := pc.SetControlMessage(ipv6.FlagInterface, true); err != nil {
		t.Skipf("the host's sockets name no receiving interface: %v", err)
	}
	group := net.ParseIP("ff05::f00d:5ea1")
	for _, ifi := range usable {
		if err := pc.JoinGroup(&ifi, &net.UDPAddr{IP: group}); err != nil {
			t.Fatalf("join on %s: %v", ifi.Name, err)
		}
	}
	tx, err := New(Config{LocalAddr: "[::]:0", Interfaces: []string{usable[0].Name, usable[2].Name}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Close() }()
	if err := tx.SendMulticast(group, rx.LocalAddr().(*net.UDPAddr).Port, []byte("held")); err != nil {
		t.Skipf("the host sends no IPv6 multicast: %v", err)
	}
	got := map[int]int{}
	_ = rx.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	for buf := make([]byte, 64); ; {
		_, cm, _, err := pc.ReadFrom(buf)
		if err != nil {
			break
		}
		got[cm.IfIndex]++
	}
	if len(got) == 0 {
		t.Skip("the host loops no multicast back")
	}
	if len(got) != 2 || got[usable[0].Index] != 1 || got[usable[2].Index] != 1 {
		t.Errorf("received on %v, want once each on %d and %d", got, usable[0].Index, usable[2].Index)
	}
}

// TestMulticastNeedsAKernelSocket: a socket that is neither the system's nor has a
// multicast model of its own refuses the membership and the send, and has nothing to
// rejoin.
func TestMulticastNeedsAKernelSocket(t *testing.T) {
	t.Parallel()
	l := NewFromConn(newScriptedConn())
	defer func() { _ = l.Close() }()
	group := net.ParseIP("ff35:40:fd00::f:ab00:101")
	l.RejoinGroups()
	for name, err := range map[string]error{
		"JoinGroup": l.JoinGroup(group), "LeaveGroup": l.LeaveGroup(group), "SendMulticast": l.SendMulticast(group, MatterPort, []byte{1}),
	} {
		if !errors.Is(err, ErrNoMulticastInterface) {
			t.Errorf("%s = %v, want ErrNoMulticastInterface", name, err)
		}
	}
}

// TestRejoinGroupsFollowsTheListenersInterfaces: interfaces that cannot be listed
// change nothing; of the listed ones only those the listener is held to count, and the
// group stays on record for the next call where none of them is there.
func TestRejoinGroupsFollowsTheListenersInterfaces(t *testing.T) { //nolint:paralleltest // replaces multicastInterfaces
	l, err := New(Config{LocalAddr: "[::]:0"})
	if err != nil {
		t.Skipf("no IPv6 socket here: %v", err)
	}
	defer func() { _ = l.Close() }()
	group := net.ParseIP("ff35:40:fd00::f:ab00:101")
	if err := l.JoinGroup(group); err != nil {
		t.Skipf("host has no interface that joins IPv6 multicast: %v", err)
	}
	saved := multicastInterfaces
	defer func() { multicastInterfaces = saved }()
	multicastInterfaces = func() []net.Interface { return nil }
	l.RejoinGroups()
	if err := l.LeaveGroup(group); err != nil {
		t.Fatalf("the membership went with a list that failed: %v", err)
	}
	if err := l.JoinGroup(group); !errors.Is(err, ErrNoMulticastInterface) {
		t.Fatalf("JoinGroup = %v, want ErrNoMulticastInterface", err)
	}
	multicastInterfaces = saved
	if err := l.JoinGroup(group); err != nil {
		t.Fatal(err)
	}
	l.interfaces = &[]string{"none of this host"}
	l.RejoinGroups()
	if on, kept := l.joins.on[groupKey(group)]; !kept || len(on) != 0 {
		t.Errorf("the group is joined on %v (on record: %v); want it on record and joined nowhere", on, kept)
	}
}
