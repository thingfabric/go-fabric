// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/internal/clockvar"
)

// Cases of matter.js packages/general/test/net/dns-sd/MdnsSocketTest.ts at
// effbe2151 ("receiving messages", "receiving messages IPv6 only",
// "sending messages", "message splitting", "close behavior", "reach of a
// send on a named interface"). matter.js's MdnsSocket is, here, the
// responder's sockets (socket.go: the receive loop serve, multicast,
// unicast) and its send path (answer.go: splitResponse and sendLocked,
// which combines the reach of each datagram). The receive cases drive serve
// with a scripted read function, except the one of an unparseable packet,
// which goes to Responder.receive; the send cases use the fake wire, and
// the oversized records only splitResponse.

// timeoutErr is a read deadline that passed: serve reads again.
type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

var _ net.Error = timeoutErr{}

// received is one packet serve handed on.
type received struct {
	buf     []byte
	ifIndex int
	src     *net.UDPAddr
}

// scriptedSockets is a sockets whose receive loop reads from in. handle,
// when set, runs before the packet is recorded.
type scriptedSockets struct {
	s      *sockets
	in     chan received
	mu     sync.Mutex
	got    []received
	handle func(received)
}

func newScriptedSockets(t *testing.T, family string) *scriptedSockets {
	t.Helper()
	ss := &scriptedSockets{in: make(chan received, 8)}
	ctx, cancel := context.WithCancel(context.Background())
	ss.s = &sockets{log: slog.New(slog.DiscardHandler), clk: new(clockvar.Var), cancel: cancel}
	ss.s.handle = func(buf []byte, ifIndex int, src *net.UDPAddr) {
		p := received{buf: append([]byte(nil), buf...), ifIndex: ifIndex, src: src}
		if ss.handle != nil {
			ss.handle(p)
		}
		ss.mu.Lock()
		ss.got = append(ss.got, p)
		ss.mu.Unlock()
	}
	read := func(buf []byte) (int, int, net.Addr, error) {
		select {
		case p := <-ss.in:
			return copy(buf, p.buf), p.ifIndex, p.src, nil
		case <-ctx.Done():
			return 0, 0, nil, timeoutErr{}
		}
	}
	ss.s.wg.Go(func() { ss.s.serve(ctx, family, read) })
	t.Cleanup(func() { _ = ss.s.close() })
	return ss
}

func (ss *scriptedSockets) send(t *testing.T, m *dns.Msg, ifIndex int, src *net.UDPAddr) {
	t.Helper()
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	ss.in <- received{buf: b, ifIndex: ifIndex, src: src}
}

func (ss *scriptedSockets) packets() []received {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return append([]received(nil), ss.got...)
}

// waitPackets waits until n packets were handed on; inside a synctest
// bubble its sleep is virtual time.
func (ss *scriptedSockets) waitPackets(t *testing.T, n int) []received {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := ss.packets(); len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d packets handed on, want %d", len(ss.packets()), n)
		}
		time.Sleep(time.Millisecond)
	}
}

var (
	peerV4 = &net.UDPAddr{IP: net.ParseIP("192.168.200.2"), Port: 5353}
	peerV6 = &net.UDPAddr{IP: net.ParseIP("fe80::2"), Port: 5353, Zone: "fake0"}
)

func matterQuery(name string) *dns.Msg {
	return queryMsg([]dns.Question{question(name, dns.TypePTR, false)})
}

// TestMdnsSocketReceivingParityMatterJS: "receives and parses valid DNS
// query", "receives and parses valid DNS response", "receives messages
// via IPv6" — the loop hands on each packet with its interface and
// source, and it parses as the peer sent it.
func TestMdnsSocketReceivingParityMatterJS(t *testing.T) {
	t.Parallel()
	t.Run("receives and parses valid DNS query", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ss := newScriptedSockets(t, "v4")
			ss.send(t, matterQuery("_matter._tcp.local"), 7, peerV4)
			p := ss.waitPackets(t, 1)[0]
			m, err := ParseDNSMessage(p.buf)
			if err != nil {
				t.Fatal(err)
			}
			if m.Response || len(m.Questions) != 1 || m.Questions[0].Name != "_matter._tcp.local" {
				t.Fatalf("parsed %+v, want one query for _matter._tcp.local", m)
			}
			if p.ifIndex != 7 || !p.src.IP.Equal(peerV4.IP) {
				t.Fatalf("interface %d, source %v; want 7 and %v", p.ifIndex, p.src, peerV4)
			}
		})
	})
	t.Run("receives and parses valid DNS response", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ss := newScriptedSockets(t, "v4")
			resp := newResponse(0)
			resp.Answer = []dns.RR{
				&dns.PTR{Hdr: dns.RR_Header{Name: "_matter._tcp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120}, Ptr: "TestDevice._matter._tcp.local."},
				&dns.SRV{Hdr: dns.RR_Header{Name: "TestDevice._matter._tcp.local.", Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120}, Port: 5540, Target: "device.local."},
			}
			ss.send(t, resp, 7, peerV4)
			m, err := ParseDNSMessage(ss.waitPackets(t, 1)[0].buf)
			if err != nil {
				t.Fatal(err)
			}
			if !m.Response || len(m.Answers) == 0 {
				t.Fatalf("parsed %+v, want a response with answers", m)
			}
		})
	})
	t.Run("receives messages via IPv6", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ss := newScriptedSockets(t, "v6")
			ss.send(t, matterQuery("_matter._tcp.local"), 7, peerV6)
			p := ss.waitPackets(t, 1)[0]
			m, err := ParseDNSMessage(p.buf)
			if err != nil {
				t.Fatal(err)
			}
			if m.Response || !p.src.IP.Equal(peerV6.IP) {
				t.Fatalf("parsed %+v from %v, want a query from %v", m, p.src, peerV6)
			}
		})
	})
}

// TestMdnsSocketIgnoresUnparseableParityMatterJS: "ignores unparseable
// messages" — garbage is dropped and the query after it is answered.
func TestMdnsSocketIgnoresUnparseableParityMatterJS(t *testing.T) {
	t.Parallel()
	r, w, _ := newServerFixture()
	r.receive([]byte{0xde, 0xad, 0xbe, 0xef, 0x01, 0x02, 0x03, 0x04, 0x05}, 1, dummySource)
	expectSent(t, w.take(), 0)
	deliver(t, r, anyQuery(), 1, dummySource)
	expectSent(t, w.take(), 1)
}

// TestMdnsSocketCloseParityMatterJS: "waits on close for a message
// handler still running", "ignores messages after close", "ignores
// messages received after close starts".
func TestMdnsSocketCloseParityMatterJS(t *testing.T) {
	t.Parallel()
	t.Run("waits on close for a message handler still running", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ss := newScriptedSockets(t, "v4")
			handling, gate := make(chan struct{}), make(chan struct{})
			ss.handle = func(received) {
				close(handling)
				<-gate
			}
			ss.send(t, matterQuery("_matter._tcp.local"), 7, peerV4)
			<-handling
			closed := make(chan struct{})
			go func() {
				_ = ss.s.close()
				close(closed)
			}()
			select {
			case <-closed:
				t.Fatal("close returned while the handler still ran")
			case <-time.After(20 * time.Millisecond):
			}
			close(gate)
			select {
			case <-closed:
			case <-time.After(5 * time.Second):
				t.Fatal("close did not return once the handler did")
			}
		})
	})
	for _, name := range []string{"ignores messages after close", "ignores messages received after close starts"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ss := newScriptedSockets(t, "v4")
				ss.send(t, matterQuery("_first._tcp.local"), 7, peerV4)
				ss.waitPackets(t, 1)
				if err := ss.s.close(); err != nil {
					t.Fatal(err)
				}
				ss.send(t, matterQuery("_second._tcp.local"), 7, peerV4)
				got := ss.packets()
				if len(got) != 1 {
					t.Fatalf("%d packets handed on, want only the one before the close", len(got))
				}
				if m, _ := ParseDNSMessage(got[0].buf); m.Questions[0].Name != "_first._tcp.local" {
					t.Fatalf("handed on %+v", m)
				}
				// A send after the close reaches nothing and fails nothing.
				if rc, err := ss.s.multicast([]byte{0}, link{index: 7, has4: true, has6: true}); rc != ReachNone || err != nil {
					t.Fatalf("multicast after close = %v, %v; want none", rc, err)
				}
			})
		})
	}
}

// sendOn runs sendLocked for msgs on interface 1 of r, by multicast or to
// dst.
func sendOn(r *Responder, w *fakeWire, msgs []*dns.Msg, dst *net.UDPAddr) Reach {
	r.mu.Lock()
	defer r.unlock()
	return r.sendLocked(msgs, w.link(1), dst, nil)
}

// spilled is a response of one answer and additional records over
// several datagrams.
func spilled(t *testing.T) []*dns.Msg {
	t.Helper()
	extra := make([]dns.RR, 0, 40)
	for i := range 40 {
		extra = append(extra, &dns.TXT{
			Hdr: dns.RR_Header{Name: "TestDevice._matter._tcp.local.", Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120},
			Txt: []string{strings.Repeat(string(rune('a'+i%26)), 200)},
		})
	}
	ptr := &dns.PTR{Hdr: dns.RR_Header{Name: "_matter._tcp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120}, Ptr: "TestDevice._matter._tcp.local."}
	msgs := splitResponse(0, []dns.RR{ptr}, extra)
	if len(msgs) < 3 {
		t.Fatalf("%d datagrams, want the additional records spilled over several", len(msgs))
	}
	return msgs
}

// failing returns a fail rule giving the n-th datagram (from 0) rc.
func failing(n int, rc Reach) func(*dns.Msg) Reach {
	i := -1
	return func(*dns.Msg) Reach {
		i++
		if i == n {
			return rc
		}
		return ReachAll
	}
}

// TestMdnsSocketSendingParityMatterJS: "sends a response with answers",
// "sends unicast message to specific destination", "sends oversized
// answer records with warning".
func TestMdnsSocketSendingParityMatterJS(t *testing.T) {
	t.Parallel()
	t.Run("sends a response with answers", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newWiredResponder(map[int][]string{1: {serverIPv4, serverIPv6}})
		m := newResponse(0)
		m.Answer = []dns.RR{fooPTR(), fooSRV()}
		if rc := sendOn(r, w, []*dns.Msg{m}, nil); rc != ReachAll {
			t.Fatalf("reach %v, want all", rc)
		}
		got := w.take()
		if len(got) != 1 || !got[0].msg.Response || len(got[0].msg.Answer) != 2 || got[0].dst != nil {
			t.Fatalf("sent %+v, want one multicast response with the two answers", got)
		}
	})
	t.Run("sends unicast message to specific destination", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newWiredResponder(map[int][]string{1: {serverIPv4, serverIPv6}})
		m := newResponse(0)
		m.Answer = []dns.RR{fooPTR()}
		sendOn(r, w, []*dns.Msg{m}, peerV4)
		got := w.take()
		if len(got) != 1 || got[0].dst == nil || got[0].dst.String() != peerV4.String() {
			t.Fatalf("sent %+v, want one packet to %v", got, peerV4)
		}
	})
	t.Run("sends oversized answer records with warning", func(t *testing.T) {
		t.Parallel()
		// One record over the message size: it is sent alone, not dropped.
		segs := make([]string, 10)
		for i := range segs {
			segs[i] = strings.Repeat("x", 250)
		}
		big := &dns.TXT{Hdr: dns.RR_Header{Name: "TestDevice._matter._tcp.local.", Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120}, Txt: segs}
		msgs := splitResponse(0, []dns.RR{big}, nil)
		if len(msgs) != 1 || len(msgs[0].Answer) != 1 {
			t.Fatalf("%d messages, want the record in one", len(msgs))
		}
		pkt, err := msgs[0].Pack()
		if err != nil {
			t.Fatal(err)
		}
		if len(pkt) <= maxMessageSize {
			t.Fatalf("packet of %d bytes, want one over %d", len(pkt), maxMessageSize)
		}
	})
}

// TestMdnsSocketReachParityMatterJS: the reach of a send on a named
// interface, combined from the reach of each datagram — "is all when
// every datagram left on every address family", "is some and sends the
// rest when one datagram left on no address family", "is some when
// ${datagram} datagram left on IPv6 only" (a later, the first), "is some
// when the last datagram of an answer with spilled additional records
// left nowhere", "is none on an interface without an address family the
// socket uses".
func TestMdnsSocketReachParityMatterJS(t *testing.T) {
	t.Parallel()
	t.Run("is all when every datagram left on every address family", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newWiredResponder(map[int][]string{1: {serverIPv4, serverIPv6}})
		msgs := spilled(t)
		if rc := sendOn(r, w, msgs, nil); rc != ReachAll {
			t.Fatalf("reach %v, want all", rc)
		}
		if got := len(w.take()); got != len(msgs) {
			t.Fatalf("%d datagrams left, want %d", got, len(msgs))
		}
	})
	t.Run("is some and sends the rest when one datagram left on no address family", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newWiredResponder(map[int][]string{1: {serverIPv4, serverIPv6}})
		msgs := spilled(t)
		w.setFail(failing(0, ReachFailed))
		if rc := sendOn(r, w, msgs, nil); rc != ReachSome {
			t.Fatalf("reach %v, want some", rc)
		}
		if got := len(w.take()); got != len(msgs)-1 {
			t.Fatalf("%d datagrams left, want every one after the failed first (%d)", got, len(msgs)-1)
		}
	})
	for _, c := range []struct {
		datagram string
		n        int
	}{{"a later", 1}, {"the first", 0}} {
		t.Run("is some when "+c.datagram+" datagram left on IPv6 only", func(t *testing.T) {
			t.Parallel()
			r, w, _ := newWiredResponder(map[int][]string{1: {serverIPv4, serverIPv6}})
			msgs := spilled(t)
			w.setFail(failing(c.n, ReachSome))
			if rc := sendOn(r, w, msgs, nil); rc != ReachSome {
				t.Fatalf("reach %v, want some", rc)
			}
			if got := len(w.take()); got != len(msgs) {
				t.Fatalf("%d datagrams left, want all %d (one on one family)", got, len(msgs))
			}
		})
	}
	t.Run("is some when the last datagram of an answer with spilled additional records left nowhere", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newWiredResponder(map[int][]string{1: {serverIPv4, serverIPv6}})
		msgs := spilled(t)
		w.setFail(failing(len(msgs)-1, ReachFailed))
		if rc := sendOn(r, w, msgs, nil); rc != ReachSome {
			t.Fatalf("reach %v, want some", rc)
		}
		if got := len(w.take()); got != len(msgs)-1 {
			t.Fatalf("%d datagrams left, want %d", got, len(msgs)-1)
		}
	})
	t.Run("is none on an interface without an address family the socket uses", func(t *testing.T) {
		t.Parallel()
		// No IPv4 socket (as enableIpv4 false) and an interface with IPv4
		// only: nothing is tried.
		s := &sockets{log: slog.New(slog.DiscardHandler), clk: new(clockvar.Var)}
		rc, err := s.multicast([]byte{0}, link{index: 1, name: "fake0", has4: true})
		if rc != ReachNone || err != nil {
			t.Fatalf("multicast = %v, %v; want none and no error", rc, err)
		}
	})
}
