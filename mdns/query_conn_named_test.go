// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/clockvar"
)

var discardLog = slog.New(slog.DiscardHandler)

// TestOpenQueryConnOnRefusesNames: a name no interface carries is an error
// that has it, as are an empty and a repeated one.
func TestOpenQueryConnOnRefusesNames(t *testing.T) {
	t.Parallel()
	for want, names := range map[string][]string{
		`no interface "gofabric-none0"`: {"gofabric-none0"},
		"Interfaces[0] is empty":        {""},
	} {
		if c, err := OpenQueryConnOn(names, discardLog); err == nil || c != nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", names, err, want)
		}
	}
}

// TestOpenQueryConnOnEmptyIsEveryInterface: no name is OpenQueryConn.
func TestOpenQueryConnOnEmptyIsEveryInterface(t *testing.T) {
	t.Parallel()
	c, err := OpenQueryConnOn(nil, discardLog)
	if err != nil {
		t.Skipf("no mDNS query socket on this host: %v", err)
	}
	defer func() { _ = c.Close() }()
	if _, ok := c.(*multicastQueryConn); !ok {
		t.Fatalf("a %T, want the connection of OpenQueryConn", c)
	}
}

// TestNamedQueryConnDropsOtherInterfaces: a message is taken by the interface
// it arrived on, and one whose interface is not known is not.
func TestNamedQueryConnDropsOtherInterfaces(t *testing.T) {
	t.Parallel()
	c := &namedQueryConn{out: make(chan QueryResponse, 4)}
	c.receive([]byte("early"), 2, nil) // before the interfaces were listed
	c.used.Store(&map[int]bool{2: true})
	c.receive([]byte("other"), 3, nil)
	c.receive([]byte("unknown"), 0, nil)
	c.receive([]byte("own"), 2, nil)
	if got := <-c.out; string(got.Msg) != "own" || got.IfIndex != 2 || len(c.out) != 0 {
		t.Fatalf("took %q of %d and %d more, want own of 2 alone", got.Msg, got.IfIndex, len(c.out))
	}
}

// twoInterfaces are two interfaces of the host that carry multicast and have
// an address; without them the test is skipped.
func twoInterfaces(t *testing.T) (a, b net.Interface) {
	t.Helper()
	var usable []net.Interface
	for _, ifi := range listMulticastInterfaces() {
		if h := hostIfaceOf(ifi); !h.loopback && len(h.ips) > 0 {
			usable = append(usable, ifi)
		}
	}
	if len(usable) < 2 {
		t.Skipf("the host has %d multicast interfaces with an address, the test needs two", len(usable))
	}
	return usable[0], usable[1]
}

// everywhere is a pair of sockets on every interface, whose datagrams go to
// got with the interface they arrived on.
func everywhere(t *testing.T, got chan<- QueryResponse) *sockets {
	t.Helper()
	var clk clockvar.Var
	s, err := openSockets(nil, discardLog, &clk, func(b []byte, ifIndex int, _ *net.UDPAddr) {
		select {
		case got <- QueryResponse{Msg: slices.Clone(b), IfIndex: ifIndex}:
		default:
		}
	})
	if err != nil {
		t.Skipf("no mDNS sockets on this host: %v", err)
	}
	t.Cleanup(func() { _ = s.close() })
	return s
}

// hear passes what comes in from ch to each until done answers true. It gives up
// after two seconds: a host need not loop a multicast back.
func hear(t *testing.T, ch <-chan QueryResponse, each func(QueryResponse), done func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for !done() {
		select {
		case r := <-ch:
			each(r)
		case <-ctx.Done():
			return
		}
	}
}

// TestNamedQueryConnHoldsToItsInterface: of two interfaces a query leaves on
// the named one only, and a message sent on the other is not heard, on real
// sockets, while a second pair of sockets is a member of the groups on both.
// A last message, sent after the one that must not come, ends the listening: a
// socket hands out its messages in the order they came, so once the last one
// came by each family, the one before it would have come too.
func TestNamedQueryConnHoldsToItsInterface(t *testing.T) {
	a, b := twoInterfaces(t)
	got := make(chan QueryResponse, 64)
	all := everywhere(t, got)
	c, err := OpenQueryConnOn([]string{a.Name}, discardLog)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	send := func(msg []byte, ifi net.Interface) (copies int) {
		l := all.link(ifi.Index)
		if reach, err := all.multicast(msg, l); reach != ReachAll {
			t.Skipf("the host sends no multicast on %s: %v", ifi.Name, err)
		}
		for _, sent := range []bool{l.has4 && all.pc4 != nil, l.has6 && all.pc6 != nil} {
			if sent {
				copies++
			}
		}
		return copies
	}

	query, last := []byte("gofabric-881-query-0123456789abcdef"), []byte("gofabric-881-last-0123456789abcdef")
	if err := c.Send(query); err != nil {
		t.Skipf("the host sends no multicast on %s: %v", a.Name, err)
	}
	left := map[int]bool{}
	missing := send(last, a) + send(last, b)
	hear(t, got, func(r QueryResponse) {
		switch {
		case bytes.Equal(r.Msg, query):
			left[r.IfIndex] = true
		case bytes.Equal(r.Msg, last):
			missing--
		}
	}, func() bool { return missing <= 0 })
	if len(left) == 0 {
		t.Skip("the host loops no multicast back")
	}
	if len(left) != 1 || !left[a.Index] {
		t.Fatalf("the query left on the interfaces %v, want %d alone", left, a.Index)
	}

	other, own := []byte("gofabric-881-other-0123456789abcdef"), []byte("gofabric-881-own-0123456789abcdef")
	send(other, b)
	want, heard := send(own, a), 0
	hear(t, c.Responses(), func(r QueryResponse) {
		if r.IfIndex != a.Index || bytes.Equal(r.Msg, other) {
			t.Errorf("heard %q on interface %d, want %d alone", r.Msg, r.IfIndex, a.Index)
		}
		if bytes.Equal(r.Msg, own) {
			heard++
		}
	}, func() bool { return heard >= want })
	if heard == 0 {
		t.Error("a message on the named interface is not heard")
	}
}

// TestNamedQueryConnJoinsLater: an interface that was not up when the
// connection opened is joined by the next message, which goes out on it.
func TestNamedQueryConnJoinsLater(t *testing.T) {
	t.Parallel()
	var ifi *net.Interface
	for _, i := range listMulticastInterfaces() {
		if h := hostIfaceOf(i); !h.loopback && len(h.ips) > 0 {
			ifi = &i
			break
		}
	}
	if ifi == nil {
		t.Skip("the host has no multicast interface with an address")
	}
	c := newNamedQueryConn([]string{ifi.Name}, slog.New(slog.DiscardHandler))
	if err := c.wire.open(nil); err != nil {
		t.Skipf("no mDNS sockets on this host: %v", err)
	}
	defer func() { _ = c.wire.close() }()
	if len(c.wire.joined4)+len(c.wire.joined6) != 0 {
		t.Fatal("joined an interface at open")
	}
	err := c.Send([]byte("gofabric-881-later-0123456789abcdef"))
	if !c.wire.joined4[ifi.Index] && !c.wire.joined6[ifi.Index] || len(c.wire.joined4) > 1 || len(c.wire.joined6) > 1 {
		t.Fatalf("joined %v and %v (%v), want interface %d alone", c.wire.joined4, c.wire.joined6, err, ifi.Index)
	}
}
