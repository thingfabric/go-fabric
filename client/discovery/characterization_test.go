// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

// The TestCharacterization_* tests hold what a caller, a callback and the
// network see of the record cache, whatever runs it inside: which query
// packets leave and when, in which order callbacks run, what a getter
// answers, and what Close and an ended context do. They use the exported
// methods only and run in synctest bubbles on the module's test clock, so
// a bubble that ends also shows that no goroutine of the cache is left.
//
// A test named TestCharacterizationToday_* pins a behaviour that belongs
// to the single goroutine owning the cache today and that goes with it;
// its comment says what replaces it. Every other one must pass unchanged
// on the next concurrency model.

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/mdns"
)

const (
	chInstA = "AAAAAAAAAAAAAAAA._matterc._udp.local"
	chInstB = "BBBBBBBBBBBBBBBB._matterc._udp.local"
	chHostA = "hosta.local"
	chHostB = "hostb.local"
	chType  = "_matterc._udp.local"
)

// lan is a cache on an in-memory link inside a synctest bubble.
type lan struct {
	t     *testing.T
	names *discovery.Names
	clk   *clocktest.Fake
	begin time.Time
	out   chan mdns.QueryResponse
	log   lockedBuffer
	// timersLeft is how many timers may stay armed after Close. A scanner
	// still open when its cache closes leaves its clean-up timer behind.
	timersLeft int

	// mu guards the fields below.
	mu     sync.Mutex
	sent   []packet
	events []string
	onSend func(n int) error
	closed bool
}

// packet is one query the cache sent.
type packet struct {
	at        time.Duration
	questions []string
	answers   []string
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// characterize runs fn on a fresh cache in a bubble and closes the cache
// at its end; then the connection must be closed and no timer armed.
func characterize(t *testing.T, fn func(l *lan)) {
	t.Helper()
	characterizeJitter(t, 0, fn)
}

func characterizeJitter(t *testing.T, random uint32, fn func(l *lan)) {
	t.Helper()
	characterizeWith(t, random, slog.LevelInfo, fn)
}

// characterizeWith is characterize with the source of the retry jitter and
// the least level l.log records.
func characterizeWith(t *testing.T, random uint32, level slog.Level, fn func(l *lan)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		begin := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		l := &lan{t: t, clk: clocktest.New(begin), begin: begin, out: make(chan mdns.QueryResponse)}
		l.names = discovery.NewNamesOn(l, slog.New(slog.NewTextHandler(&l.log, &slog.HandlerOptions{Level: level})), l.clk, func() uint32 { return random })
		t.Cleanup(func() {
			if err := l.names.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			synctest.Wait()
			l.mu.Lock()
			defer l.mu.Unlock()
			if !l.closed {
				t.Error("Close left the connection open")
			}
			if p := l.clk.Pending(); p > l.timersLeft {
				t.Errorf("%d timers armed after Close", p)
			}
		})
		fn(l)
	})
}

// Send implements mdns.QueryConn.
func (l *lan) Send(msg []byte) error {
	m, err := mdns.ParseDNSMessage(msg)
	if err != nil {
		l.t.Errorf("sent message does not parse: %v", err)
		return nil
	}
	p := packet{at: l.clk.Now().Sub(l.begin)}
	for _, q := range m.Questions {
		p.questions = append(p.questions, q.Name+" "+q.Type.String())
	}
	for i := range m.Answers {
		p.answers = append(p.answers, m.Answers[i].Name+" "+m.Answers[i].Type.String())
	}
	l.mu.Lock()
	if l.closed {
		l.t.Error("a query was sent on the closed connection")
	}
	n := len(l.sent)
	l.sent = append(l.sent, p)
	l.events = append(l.events, "send")
	hook := l.onSend
	l.mu.Unlock()
	if hook != nil {
		return hook(n)
	}
	return nil
}

// Responses implements mdns.QueryConn.
func (l *lan) Responses() <-chan mdns.QueryResponse { return l.out }

// Close implements mdns.QueryConn.
func (l *lan) Close() error {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	return nil
}

func (l *lan) event(s string) {
	l.mu.Lock()
	l.events = append(l.events, s)
	l.mu.Unlock()
}

// takeEvents returns the events recorded since the last call.
func (l *lan) takeEvents() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.events
	l.events = nil
	return out
}

// take waits until the cache is idle and returns the packets sent since
// the last call.
func (l *lan) take() []packet {
	synctest.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.sent
	l.sent = nil
	return out
}

// receive hands the cache one response with the records, written as in a
// zone file ("name ttl TYPE data"; a leading "!" sets the cache-flush
// bit), and waits until the cache is idle.
func (l *lan) receive(records ...string) {
	l.t.Helper()
	l.out <- response(l.t, records...)
	synctest.Wait()
}

func response(t *testing.T, records ...string) mdns.QueryResponse {
	t.Helper()
	m := new(dns.Msg)
	m.Response = true
	for _, s := range records {
		s, flush := strings.CutPrefix(s, "!")
		rr, err := dns.NewRR(s)
		if err != nil {
			t.Fatalf("record %q: %v", s, err)
		}
		if flush {
			rr.Header().Class |= 0x8000
		}
		m.Answer = append(m.Answer, rr)
	}
	b, err := m.Pack()
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	return mdns.QueryResponse{Msg: b}
}

// advance moves the clock by d; the cache is idle again after each timer.
func (l *lan) advance(d time.Duration) {
	target := l.clk.Now().Add(d)
	for {
		synctest.Wait()
		at, ok := l.clk.Next()
		if !ok || at.After(target) {
			break
		}
		l.clk.Advance(max(at.Sub(l.clk.Now()), 0))
	}
	l.clk.Advance(target.Sub(l.clk.Now()))
	synctest.Wait()
}

func srv(name, host string) string { return "!" + name + " 120 SRV 0 0 5540 " + host }

func txt(name, entries string) string { return "!" + name + " 120 TXT " + entries }

func ptr(name, target string) string { return name + " 4500 PTR " + target }

func goodbye(record string) string {
	f := strings.SplitN(strings.TrimPrefix(record, "!"), " ", 3)
	return f[0] + " 0 " + f[2]
}

func questions(ps []packet) [][]string {
	out := make([][]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.questions)
	}
	return out
}

func times(ps []packet) []time.Duration {
	out := make([]time.Duration, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.at)
	}
	return out
}

func wantEqual[T comparable](t *testing.T, what string, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s\n got %v\nwant %v", what, got, want)
	}
}

func wantPackets(t *testing.T, what string, got []packet, want ...[]string) {
	t.Helper()
	if !slices.EqualFunc(questions(got), want, slices.Equal) {
		t.Fatalf("%s: packets\n got %q\nwant %q", what, questions(got), want)
	}
}

// background runs fn in a goroutine of the bubble; the returned function
// waits for its result.
func background[T any](fn func() T) func() T {
	ch := make(chan T, 1)
	go func() { ch <- fn() }()
	return func() T { return <-ch }
}

var errLinkDown = errors.New("link down")
