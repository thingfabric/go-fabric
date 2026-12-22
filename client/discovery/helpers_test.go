// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/mdns"
)

// fakeConn is an in-memory mdns.QueryConn: it records what is sent and
// delivers what a test injects.
type fakeConn struct {
	mu     sync.Mutex
	sent   [][]byte
	out    chan mdns.QueryResponse
	closed bool
	onSend func(msg []byte)
	// fail, when set, makes the send of the attempt-th message (from 0)
	// fail with the error it returns; the message is still recorded.
	fail     func(attempt int) error
	attempts int
	// take, when set, takes an injected response at once, in place of the
	// channel, whose reader runs whenever the scheduler lets it.
	take func(mdns.QueryResponse)
}

func newFakeConn() *fakeConn { return &fakeConn{out: make(chan mdns.QueryResponse, 256)} }

func (f *fakeConn) Send(msg []byte) error {
	f.mu.Lock()
	f.sent = append(f.sent, slices.Clone(msg))
	cb := f.onSend
	var err error
	if f.fail != nil {
		err = f.fail(f.attempts)
	}
	f.attempts++
	f.mu.Unlock()
	if cb != nil {
		cb(msg)
	}
	return err
}

// queries decodes every sent message.
func (f *fakeConn) queries(t *testing.T) []mdns.DNSMessage {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]mdns.DNSMessage, 0, len(f.sent))
	for _, b := range f.sent {
		m, err := mdns.ParseDNSMessage(b)
		if err != nil {
			t.Fatalf("sent message does not parse: %v", err)
		}
		out = append(out, m)
	}
	return out
}

func (f *fakeConn) reset() {
	f.mu.Lock()
	f.sent = nil
	f.mu.Unlock()
}

func (f *fakeConn) Responses() <-chan mdns.QueryResponse { return f.out }

func (f *fakeConn) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

// fakeClock is the test clock, a [clocktest.Fake]: timers fire only when a
// test advances it.
type fakeClock struct{ *clocktest.Fake }

func newFakeClock() *fakeClock {
	return &fakeClock{clocktest.New(time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC))}
}

// advance moves the clock forward by d, firing each due timer in time
// order and letting the cache finish with it before the next.
func (c *fakeClock) advance(n *Names, d time.Duration) {
	target := c.Now().Add(d)
	for {
		at, ok := c.Next()
		if !ok || at.After(target) {
			break
		}
		c.Advance(max(at.Sub(c.Now()), 0))
		settled(n)
	}
	c.Advance(max(target.Sub(c.Now()), 0))
	settled(n)
}

// testNames builds a cache on a fake connection and a fake clock.
func testNames(t *testing.T) (*Names, *fakeConn, *fakeClock) {
	t.Helper()
	conn := newFakeConn()
	clk := newFakeClock()
	n := newNames(conn, nil, namesConfig{
		clock:         clk,
		random:        func() uint32 { return 0 },
		interfaceName: func(i int) string { return map[int]string{0: "", 7: "eth7"}[i] },
	})
	conn.take = func(r mdns.QueryResponse) { receiveNow(n, r) }
	t.Cleanup(func() { _ = n.Close() })
	return n, conn, clk
}

// deliver feeds one response packet to the cache and waits until it is
// processed.
func deliver(t *testing.T, n *Names, ifIndex int, answers []dns.RR, extra ...dns.RR) {
	t.Helper()
	m := new(dns.Msg)
	m.Response = true
	m.Answer = answers
	m.Extra = extra
	b, err := m.Pack()
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	inTurn(t, n, func() { n.handleMessage(mdns.QueryResponse{Msg: b, IfIndex: ifIndex}) })
}

func hdr(name string, t uint16, ttl uint32, flush bool) dns.RR_Header {
	class := uint16(dns.ClassINET)
	if flush {
		class |= 0x8000
	}
	return dns.RR_Header{Name: dns.Fqdn(name), Rrtype: t, Class: class, Ttl: ttl}
}

func srvRR(name, target string, port uint16, ttl uint32, flush bool) dns.RR {
	return &dns.SRV{Hdr: hdr(name, dns.TypeSRV, ttl, flush), Target: dns.Fqdn(target), Port: port}
}

func txtRR(name string, ttl uint32, flush bool, entries ...string) dns.RR {
	return &dns.TXT{Hdr: hdr(name, dns.TypeTXT, ttl, flush), Txt: entries}
}

func aRR(name, ip string, ttl uint32, flush bool) dns.RR {
	return &dns.A{Hdr: hdr(name, dns.TypeA, ttl, flush), A: net.ParseIP(ip).To4()}
}

func aaaaRR(name, ip string, ttl uint32, flush bool) dns.RR {
	return &dns.AAAA{Hdr: hdr(name, dns.TypeAAAA, ttl, flush), AAAA: net.ParseIP(ip)}
}

func mdnsResponse(b []byte, ifIndex int) mdns.QueryResponse {
	return mdns.QueryResponse{Msg: b, IfIndex: ifIndex}
}

func ptrRR(name, target string, ttl uint32) dns.RR {
	return &dns.PTR{Hdr: hdr(name, dns.TypePTR, ttl, false), Ptr: dns.Fqdn(target)}
}

// inject delivers a response on the fake connection, as the network
// would. On a cache of testNames it is processed when inject returns, also
// when the device answers from inside a Send.
func inject(t *testing.T, c *fakeConn, ifIndex int, answers []dns.RR, extra ...dns.RR) {
	t.Helper()
	m := new(dns.Msg)
	m.Response = true
	m.Answer = answers
	m.Extra = extra
	b, err := m.Pack()
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	r := mdns.QueryResponse{Msg: b, IfIndex: ifIndex}
	if c.take != nil {
		c.take(r)
		return
	}
	c.out <- r
}

// asked reports whether any sent query asks for name/type.
func asked(t *testing.T, c *fakeConn, name string, typ mdns.DNSType) bool {
	t.Helper()
	for _, q := range c.queries(t) {
		for _, qq := range q.Questions {
			if qq.Name == name && qq.Type == typ {
				return true
			}
		}
	}
	return false
}
