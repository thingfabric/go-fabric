// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package netdiag_test

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/thread"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
	"thingfabric.dev/go-fabric/thread/netdiag"
)

// The cases of matterjs-server
// packages/ws-controller/test/ThreadDiagnosticsServiceTest.ts at 9df552b that
// its REST path has, ported by meaning onto a transport of the test; the ones
// of MeshCoP and its credentials are left out, as is the transport. The three
// of matter.js packages/thread-br-client/test/SelectSourceTest.ts at 2fc8945be
// that have no source are in TestFetchWithoutSource.

const (
	home  = "1122334455667788"
	other = "AABBCCDDEEFF0011"
)

// silentConn is a DNS-SD socket nobody answers on but the test.
type silentConn struct{ out chan mdns.QueryResponse }

func (silentConn) Send([]byte) error                      { return nil }
func (c silentConn) Responses() <-chan mdns.QueryResponse { return c.out }
func (silentConn) Close() error                           { return nil }

// bench is a service on a registry the test announces border routers to.
type bench struct {
	t        *testing.T
	conn     silentConn
	registry *brdiscovery.Registry
	*netdiag.Service
	// names are network names by border router; the default is the same
	// for all of a network.
	names map[string]string

	mu      sync.Mutex
	batches []netdiag.Batch
}

func newBench(t *testing.T, transports ...netdiag.Transport) *bench {
	t.Helper()
	b := &bench{t: t}
	b.start(transports...)
	return b
}

// start sets the service up with the transports.
func (b *bench) start(transports ...netdiag.Transport) {
	b.t.Helper()
	b.conn = silentConn{make(chan mdns.QueryResponse)}
	log := slog.New(slog.DiscardHandler)
	names := discovery.NewNames(b.conn, log)
	b.registry = brdiscovery.New(names, brdiscovery.Config{Logger: log})
	b.Service = netdiag.New(netdiag.Config{Registry: b.registry, Transports: transports, Logger: log})
	b.OnBatch(func(batch netdiag.Batch) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.batches = append(b.batches, batch)
	})
	b.t.Cleanup(func() {
		if err := b.Close(context.Background()); err != nil {
			b.t.Error(err)
		}
		b.registry.Close()
		_ = names.Close()
	})
}

func (b *bench) told() []netdiag.Batch {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.batches)
}

func escaped(s string) string {
	raw, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	var sb strings.Builder
	for _, c := range raw {
		fmt.Fprintf(&sb, "\\%03d", c)
	}
	return sb.String()
}

// announce is the border router xa of network with the addresses, its records
// living ttl seconds; 0 takes them back.
func (b *bench) announce(xa, network string, ttl uint32, addresses ...string) {
	b.t.Helper()
	instance, host := "BR-"+xa+"._meshcop._udp.local.", "br-"+strings.ToLower(xa)+".local."
	networkName := cmp.Or(b.names[xa], "Net-"+network[:2])
	header := func(name string, typ uint16) dns.RR_Header {
		return dns.RR_Header{Name: name, Rrtype: typ, Class: dns.ClassINET | 0x8000, Ttl: ttl}
	}
	m := new(dns.Msg)
	m.Response = true
	m.Answer = []dns.RR{
		&dns.SRV{Hdr: header(instance, dns.TypeSRV), Target: host, Port: 49154},
		&dns.TXT{Hdr: header(instance, dns.TypeTXT), Txt: []string{"xa=" + escaped(xa), "xp=" + escaped(network), "nn=" + networkName}},
	}
	for _, a := range addresses {
		if ip := net.ParseIP(a); ip.To4() != nil {
			m.Extra = append(m.Extra, &dns.A{Hdr: header(host, dns.TypeA), A: ip})
		} else {
			m.Extra = append(m.Extra, &dns.AAAA{Hdr: header(host, dns.TypeAAAA), AAAA: ip})
		}
	}
	raw, err := m.Pack()
	if err != nil {
		b.t.Fatal(err)
	}
	b.conn.out <- mdns.QueryResponse{Msg: raw}
	synctest.Wait()
}

// day outlives every case.
const day = 86400

func (b *bench) fetch(network string, force bool) netdiag.Batch {
	b.t.Helper()
	batch, ok, err := b.Fetch(b.t.Context(), network, force)
	if err != nil || !ok {
		b.t.Fatalf("fetch %s: %v, %v", network, ok, err)
	}
	return batch
}

// transport opens sources that answer with nodes.
type transport struct {
	// serves are the border routers it reaches; nil is all.
	serves func(brdiscovery.Entry) bool
	// openTakes and openErr are how long an answer takes and what it is.
	openTakes time.Duration
	openErr   error
	// takes is openTakes per border router.
	takes func(brdiscovery.Entry) time.Duration
	// answers is the network a border router says it is in; nil is the one
	// it announces.
	answers []byte
	// query runs a query; nil answers one node.
	query func(ctx context.Context, node func(thread.DiagnosticResponse)) error

	mu      sync.Mutex
	opened  []string
	limits  []time.Duration // what each Open had left
	queried []string

	active, most atomic.Int32
}

func (tr *transport) Open(ctx context.Context, br brdiscovery.Entry) (netdiag.Source, bool, error) {
	tr.mu.Lock()
	tr.opened = append(tr.opened, br.ExtAddress)
	if at, ok := ctx.Deadline(); ok {
		tr.limits = append(tr.limits, time.Until(at))
	}
	tr.mu.Unlock()
	takes := tr.openTakes
	if tr.takes != nil {
		takes = tr.takes(br)
	}
	select {
	case <-time.After(takes):
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	if tr.openErr != nil || tr.serves != nil && !tr.serves(br) {
		return nil, false, tr.openErr
	}
	network := tr.answers
	if network == nil {
		network, _ = hex.DecodeString(br.ExtPanID)
	}
	return &source{tr: tr, br: br.ExtAddress, network: network}, true, nil
}

func (tr *transport) counts() (opened, queried int) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return len(tr.opened), len(tr.queried)
}

// history is the border routers opened so far, in order.
func (tr *transport) history() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.opened)
}

type source struct {
	tr      *transport
	br      string
	network []byte
}

func (s *source) Kind() netdiag.Kind { return netdiag.KindOTBRREST }
func (s *source) ExtPANID() []byte   { return s.network }

func (s *source) Query(ctx context.Context, node func(thread.DiagnosticResponse)) error {
	s.tr.mu.Lock()
	s.tr.queried = append(s.tr.queried, s.br)
	s.tr.mu.Unlock()
	n := s.tr.active.Add(1)
	defer s.tr.active.Add(-1)
	for {
		if most := s.tr.most.Load(); n <= most || s.tr.most.CompareAndSwap(most, n) {
			break
		}
	}
	if s.tr.query != nil {
		return s.tr.query(ctx, node)
	}
	node(nodeAt(0x4800))
	return nil
}

func nodeAt(rloc16 uint16) thread.DiagnosticResponse {
	return thread.DiagnosticResponse{Rloc16: &rloc16}
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// bubble runs f on a bench of its own in a synctest bubble.
func bubble(t *testing.T, name string, f func(b *bench)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) { f(&bench{t: t}) })
	})
}

// The first fetch, the cache, its lifetime and a forced fetch.
func TestFetchAndCache(t *testing.T) {
	t.Parallel()
	bubble(t, "within the lifetime", func(b *bench) {
		tr := &transport{}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		first := b.fetch(home, false)
		if first.Partial != "" || len(first.Nodes) != 1 || first.Source != netdiag.KindOTBRREST || first.ExtPANID != home || first.NetworkName != "Net-11" || !first.CollectedAt.Equal(time.Now()) {
			b.t.Errorf("batch %+v", first)
		}
		time.Sleep(netdiag.Lifetime - time.Second)
		again := b.fetch(strings.ToLower(home), false)
		if o, q := tr.counts(); o != 1 || q != 1 || !again.CollectedAt.Equal(first.CollectedAt) {
			b.t.Errorf("%d opened, %d queried, batch %+v", o, q, again)
		}
		if d, expires := b.Remaining(first); !expires || d != time.Second {
			b.t.Errorf("remaining %s, %v", d, expires)
		}
		if len(b.Cached()) != 1 {
			b.t.Errorf("cached %+v", b.Cached())
		}
		time.Sleep(time.Second)
		if len(b.Cached()) != 0 {
			b.t.Error("a batch past its lifetime is listed")
		}
		if d, expires := b.Remaining(first); !expires || d != 0 {
			b.t.Errorf("remaining %s, %v past the lifetime", d, expires)
		}
		b.fetch(home, false)
		if o, q := tr.counts(); o != 1 || q != 2 {
			b.t.Errorf("%d opened, %d queried after the lifetime", o, q)
		}
	})
	bubble(t, "forced", func(b *bench) {
		tr := &transport{}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		b.fetch(home, false)
		b.fetch(home, true)
		if o, q := tr.counts(); o != 1 || q != 2 {
			b.t.Errorf("%d opened, %d queried", o, q)
		}
		synctest.Wait()
		if told := b.told(); len(told) != 2 || len(told[0].Nodes) != 1 {
			b.t.Errorf("told %+v", told)
		}
	})
}

// Nothing to ask, and which reason says so.
func TestFetchWithoutSource(t *testing.T) {
	t.Parallel()
	expect := func(b *bench, got netdiag.Batch, reason netdiag.Reason) {
		b.t.Helper()
		if got.Partial != reason || got.Source != "" || len(got.Nodes) != 0 || !got.Partial.Terminal() {
			b.t.Errorf("batch %+v, want %s", got, reason)
		}
	}
	bubble(t, "no border router", func(b *bench) {
		tr := &transport{}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", other, day, "fd00::1")
		batch := b.fetch(home, false)
		expect(b, batch, netdiag.ReasonBorderRouterUnreachable)
		time.Sleep(2 * netdiag.Lifetime)
		if cached := b.Cached(); len(cached) != 1 || cached[0].Partial != netdiag.ReasonBorderRouterUnreachable {
			b.t.Errorf("cached %+v", cached)
		}
		if _, expires := b.Remaining(batch); expires {
			b.t.Error("a batch a failure ended expires")
		}
	})
	bubble(t, "no address", func(b *bench) {
		tr := &transport{}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day)
		expect(b, b.fetch(home, false), netdiag.ReasonBorderRouterUnreachable)
		if o, _ := tr.counts(); o != 0 {
			b.t.Errorf("%d opened", o)
		}
		// Own: the address that comes later is asked by the next fetch.
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		if batch := b.fetch(home, false); batch.Partial != "" {
			b.t.Errorf("batch %+v", batch)
		}
	})
	bubble(t, "a miss is kept until forced", func(b *bench) {
		var reached atomic.Bool
		tr := &transport{serves: func(brdiscovery.Entry) bool { return reached.Load() }}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		expect(b, b.fetch(home, false), netdiag.ReasonNoSource)
		reached.Store(true)
		expect(b, b.fetch(home, false), netdiag.ReasonNoSource)
		if o, _ := tr.counts(); o != 1 {
			b.t.Errorf("%d opened", o)
		}
		if batch := b.fetch(home, true); batch.Partial != "" || len(batch.Nodes) != 1 {
			b.t.Errorf("batch %+v", batch)
		}
		if o, _ := tr.counts(); o != 2 {
			b.t.Errorf("%d opened", o)
		}
	})
	// Own: another address asks again without force.
	bubble(t, "another address", func(b *bench) {
		tr := &transport{serves: func(e brdiscovery.Entry) bool {
			return slices.Contains(e.Addresses, netip.MustParseAddr("fd00::2"))
		}}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		expect(b, b.fetch(home, false), netdiag.ReasonNoSource)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1", "fd00::2")
		if batch := b.fetch(home, false); batch.Partial != "" {
			b.t.Errorf("batch %+v", batch)
		}
	})
	bubble(t, "an error, another network", func(b *bench) {
		b.start(&transport{openErr: errors.New("boom")}, &transport{answers: []byte{1, 2, 3, 4, 5, 6, 7, 8}})
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		expect(b, b.fetch(home, false), netdiag.ReasonNoSource)
	})
}

// The reasons of a failure, and own: any other failure and one after nodes
// arrived. A source that failed is opened again.
func TestFetchOfAFailingSource(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		nodes  int
		reason netdiag.Reason
	}{
		"unreachable": {err: fmt.Errorf("x: %w", netdiag.ErrUnreachable), reason: netdiag.ReasonUnreachable},
		"protocol":    {err: fmt.Errorf("x: %w", netdiag.ErrProtocol), reason: netdiag.ReasonProtocol},
		"another":     {err: errors.New("x"), reason: netdiag.ReasonTimeout},
		"after nodes": {err: netdiag.ErrUnreachable, nodes: 2, reason: netdiag.ReasonUnreachable},
	} {
		bubble(t, name, func(b *bench) {
			tr := &transport{query: func(_ context.Context, node func(thread.DiagnosticResponse)) error {
				for i := range tc.nodes {
					node(nodeAt(uint16(i)))
				}
				return tc.err
			}}
			b.start(tr)
			b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
			if batch := b.fetch(home, false); batch.Partial != tc.reason || len(batch.Nodes) != tc.nodes || batch.Source != netdiag.KindOTBRREST {
				b.t.Errorf("batch %+v", batch)
			}
			b.fetch(home, true)
			if o, q := tr.counts(); o != 2 || q != 2 {
				b.t.Errorf("%d opened, %d queried", o, q)
			}
		})
	}
}

// Callers of one network share its collection.
func TestFetchShared(t *testing.T) {
	t.Parallel()
	bubble(t, "one network", func(b *bench) {
		tr := &transport{openTakes: time.Second, query: func(ctx context.Context, node func(thread.DiagnosticResponse)) error {
			node(nodeAt(1))
			return pause(ctx, time.Second)
		}}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				if batch := b.fetch(home, false); batch.Partial != "" || len(batch.Nodes) != 1 {
					b.t.Errorf("batch %+v", batch)
				}
			})
		}
		wg.Wait()
		if o, q := tr.counts(); o != 1 || q != 1 {
			b.t.Errorf("%d opened, %d queried for five callers", o, q)
		}
	})
	bubble(t, "two networks", func(b *bench) {
		tr := &transport{query: func(ctx context.Context, _ func(thread.DiagnosticResponse)) error { return pause(ctx, time.Second) }}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		b.announce("BBBBBBBBBBBBBBBB", other, day, "fd00::2")
		var wg sync.WaitGroup
		wg.Go(func() { b.fetch(home, true) })
		wg.Go(func() { b.fetch(other, true) })
		wg.Wait()
		if tr.most.Load() != 2 {
			b.t.Errorf("%d collections at once", tr.most.Load())
		}
	})
	bubble(t, "forced beside a running one", func(b *bench) {
		tr := &transport{query: func(ctx context.Context, node func(thread.DiagnosticResponse)) error {
			node(nodeAt(1))
			return pause(ctx, 20*time.Second)
		}}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		if batch := b.fetch(home, false); batch.Partial != netdiag.ReasonInProgress {
			b.t.Errorf("batch %+v", batch)
		}
		start := time.Now()
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() { b.fetch(home, true) })
		}
		// Own: a caller that does not wait that long.
		impatient, cancel := context.WithTimeout(b.t.Context(), time.Second)
		defer cancel()
		if _, _, err := b.Fetch(impatient, home, true); !errors.Is(err, context.DeadlineExceeded) {
			b.t.Errorf("impatient: %v", err)
		}
		wg.Wait()
		if took := time.Since(start); took != 20*time.Second {
			b.t.Errorf("the second collection's first batch after %s", took)
		}
		// Own: the three callers share the second one.
		if _, q := tr.counts(); q != 2 || tr.most.Load() != 1 {
			b.t.Errorf("%d queries, %d at once", q, tr.most.Load())
		}
	})
}

// A source that streams: the first batch, the partial ones, a failure behind
// the first.
func TestFetchOfASlowSource(t *testing.T) {
	t.Parallel()
	bubble(t, "streaming", func(b *bench) {
		tr := &transport{query: func(ctx context.Context, node func(thread.DiagnosticResponse)) error {
			for i, wait := range []time.Duration{2 * time.Second, 5 * time.Second, 2 * time.Second, 8 * time.Second} {
				if err := pause(ctx, wait); err != nil {
					return err
				}
				node(nodeAt(uint16(i)))
			}
			node(thread.DiagnosticResponse{})
			node(thread.DiagnosticResponse{})
			node(thread.DiagnosticResponse{ExtMACAddress: []byte{1}})
			node(thread.DiagnosticResponse{ExtMACAddress: []byte{1}})
			return nil
		}}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		start := time.Now()
		first := b.fetch(home, false)
		if first.Partial != netdiag.ReasonInProgress || len(first.Nodes) != 1 || time.Since(start) != 5*time.Second {
			b.t.Errorf("first batch %+v after %s", first, time.Since(start))
		}
		if d, expires := b.Remaining(first); !expires || d != netdiag.Lifetime {
			b.t.Errorf("remaining %s, %v", d, expires)
		}
		time.Sleep(time.Minute)
		told := b.told()
		got := make([]string, 0, len(told))
		for _, batch := range told {
			got = append(got, fmt.Sprintf("%s %d %q", batch.CollectedAt.Sub(start), len(batch.Nodes), batch.Partial))
		}
		// Nodes at 2, 7, 9 and 17 s: the pause after the third is the first
		// of 5 s.
		if want := []string{`5s 1 "in_progress"`, `14s 3 "in_progress"`, `17s 7 ""`}; !slices.Equal(got, want) {
			b.t.Errorf("told %q, want %q", got, want)
		}
	})
	bubble(t, "no node yet, then a failure", func(b *bench) {
		tr := &transport{query: func(ctx context.Context, _ func(thread.DiagnosticResponse)) error {
			_ = pause(ctx, 30*time.Second)
			return netdiag.ErrProtocol
		}}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		first := b.fetch(home, false)
		if first.Partial != netdiag.ReasonNoResponsesYet || first.Partial.Terminal() || first.Source != netdiag.KindOTBRREST {
			b.t.Errorf("batch %+v", first)
		}
		// Own: a caller that joins later gets the latest batch at once.
		at := time.Now()
		b.fetch(home, false)
		if !time.Now().Equal(at) {
			b.t.Error("a later caller waited")
		}
		time.Sleep(time.Minute)
		if cached := b.Cached(); len(cached) != 1 || cached[0].Partial != netdiag.ReasonProtocol {
			b.t.Errorf("cached %+v", cached)
		}
	})
	// Own: a border router that never answers.
	bubble(t, "never", func(b *bench) {
		tr := &transport{query: func(ctx context.Context, _ func(thread.DiagnosticResponse)) error {
			<-ctx.Done()
			return netdiag.ErrUnreachable
		}}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		b.fetch(home, false)
		time.Sleep(5 * time.Minute)
		if cached := b.Cached(); len(cached) != 1 || cached[0].Partial != netdiag.ReasonTimeout {
			b.t.Errorf("cached %+v", cached)
		}
		if tr.active.Load() != 0 {
			b.t.Error("the query still runs")
		}
	})
	bubble(t, "never opened", func(b *bench) {
		tr := &transport{openTakes: 24 * time.Hour}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		if batch := b.fetch(home, false); !batch.Partial.Terminal() || batch.NetworkName != "Net-11" {
			b.t.Errorf("batch %+v", batch)
		}
	})
}

// The probe of a border router that appears; its port and time are the
// transport's. Own: every border router is asked, so one that alone serves its network is found.
func TestBorderRouterIsAskedWhenItAppears(t *testing.T) {
	t.Parallel()
	bubble(t, "each once", func(b *bench) {
		tr := &transport{serves: func(e brdiscovery.Entry) bool { return e.ExtAddress == "BBBBBBBBBBBBBBBB" }}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		b.announce("BBBBBBBBBBBBBBBB", home, day, "fd00::2")
		if o, q := tr.counts(); o != 2 || q != 0 {
			b.t.Errorf("%d opened, %d queried", o, q)
		}
		for range 3 {
			b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1", "fd00::3")
		}
		if o, _ := tr.counts(); o != 2 {
			b.t.Errorf("%d opened after updates", o)
		}
		if batch := b.fetch(home, false); batch.Partial != "" || !slices.Equal(tr.queried, []string{"BBBBBBBBBBBBBBBB"}) {
			b.t.Errorf("batch %+v from %v", batch, tr.queried)
		}
	})
	// Own: a border router known by its link-local address alone comes last.
	bubble(t, "in order", func(b *bench) {
		tr := &transport{}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fe80::1")
		b.announce("BBBBBBBBBBBBBBBB", home, day, "fd00::2")
		b.fetch(home, false)
		if !slices.Equal(tr.queried, []string{"BBBBBBBBBBBBBBBB"}) {
			b.t.Errorf("queried %v", tr.queried)
		}
	})
	for _, left := range []bool{false, true} {
		bubble(t, fmt.Sprintf("removed, another left %v", left), func(b *bench) {
			tr := &transport{}
			b.start(tr)
			b.announce("AAAAAAAAAAAAAAAA", home, 120, "fd00::1")
			if left {
				b.announce("BBBBBBBBBBBBBBBB", home, day, "fd00::2")
			}
			b.fetch(home, false)
			b.announce("AAAAAAAAAAAAAAAA", home, 0, "fd00::1")
			for range 2 {
				time.Sleep(brdiscovery.StaleRetention/2 + time.Minute)
				if left {
					b.announce("BBBBBBBBBBBBBBBB", home, day, "fd00::2")
				}
			}
			if n := len(b.registry.List()); left && n != 1 || !left && n != 0 {
				b.t.Fatalf("%d border routers", n)
			}
			batch := b.fetch(home, true)
			if left && (batch.Partial != "" || tr.queried[1] != "BBBBBBBBBBBBBBBB") {
				b.t.Errorf("batch %+v from %v", batch, tr.queried)
			}
			if !left && (batch.Partial != netdiag.ReasonBorderRouterUnreachable || batch.NetworkName != "Net-11") {
				b.t.Errorf("batch %+v, want the network unreachable under its last name", batch)
			}
			// It is asked again when it is back.
			b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
			if last := tr.opened[len(tr.opened)-1]; last != "AAAAAAAAAAAAAAAA" || len(tr.opened) < 2 {
				b.t.Errorf("opened %v", tr.opened)
			}
		})
	}
}

// Every network of the registry, forced and not.
func TestRefreshAll(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := &transport{}
		b := newBench(t, tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		b.announce("BBBBBBBBBBBBBBBB", home, day, "fd00::2")
		b.announce("CCCCCCCCCCCCCCCC", other, day, "fd00::3")
		for _, step := range []struct {
			force   bool
			queried int
		}{{false, 2}, {false, 2}, {true, 4}} {
			b.RefreshAll(step.force)
			synctest.Wait()
			if _, q := tr.counts(); q != step.queried || len(b.Cached()) != 2 {
				t.Errorf("force %v: %d queried, %d cached", step.force, q, len(b.Cached()))
			}
		}
	})
}

// Calls beside a running collection wait for nothing: those with force are
// followed by one collection, which a forced fetch shares, and those without by
// none.
func TestRefreshAllBesideARunningCollection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := &transport{query: func(ctx context.Context, node func(thread.DiagnosticResponse)) error {
			node(nodeAt(0x4800))
			return pause(ctx, time.Minute)
		}}
		b := newBench(t, tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		b.RefreshAll(false)
		synctest.Wait()
		before := runtime.NumGoroutine()
		for range 1000 {
			b.RefreshAll(true)
			b.RefreshAll(false)
		}
		synctest.Wait()
		// Other tests run beside this one: far below one per call.
		if more := runtime.NumGoroutine() - before; more > 500 {
			t.Errorf("%d goroutines more after 2000 calls beside a collection", more)
		}
		if _, q := tr.counts(); q != 1 {
			t.Errorf("%d collections beside each other", q)
		}
		b.fetch(home, true) // 5 s into the one that follows
		if _, q := tr.counts(); q != 2 {
			t.Errorf("%d collections once the first ended, want the one that follows", q)
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if _, q := tr.counts(); q != 2 {
			t.Errorf("%d collections in the end, want 2", q)
		}

		// One that is to follow does not begin once the service closed.
		b.RefreshAll(true)
		synctest.Wait()
		b.RefreshAll(true)
		if err := b.Close(t.Context()); err != nil {
			t.Error(err)
		}
		if _, q := tr.counts(); q != 3 {
			t.Errorf("%d collections after Close, want 3", q)
		}
	})
}

// Nothing without the host's transport.
func TestNoTransportNoService(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		if netdiag.New(netdiag.Config{Transports: []netdiag.Transport{&transport{}}}) != nil {
			t.Error("a service without a registry")
		}
		b := newBench(t)
		if b.Service != nil {
			t.Fatal("a service without a transport")
		}
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		b.RefreshAll(true)
		if _, ok, err := b.Fetch(t.Context(), home, true); ok || err != nil {
			t.Errorf("fetch: %v, %v", ok, err)
		}
		if _, expires := b.Remaining(netdiag.Batch{}); expires || b.Cached() != nil {
			t.Error("a nil service has batches")
		}
		b.OnBatch(nil)()
	})
}

// A key that is no extended PAN id.
func TestFetchRefusesAnInvalidNetwork(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, &transport{})
		for _, id := range []string{"not-hex", "", "11", home + "00"} {
			if _, ok, err := b.Fetch(t.Context(), id, false); ok || !errors.Is(err, netdiag.ErrExtPANID) {
				t.Errorf("%q: %v, %v", id, ok, err)
			}
		}
		// Own: the ids a caller makes up do not grow the cache without end.
		for i := range 300 {
			b.fetch(fmt.Sprintf("%016X", i), false)
		}
		if cached := b.Cached(); len(cached) != 256 || cached[0].ExtPANID != fmt.Sprintf("%016X", 44) {
			t.Errorf("%d cached, the first %s", len(cached), cached[0].ExtPANID)
		}
	})
}

// Close ends what runs, waits for it and
// leaves the service without answers.
func TestClose(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tr := &transport{query: func(ctx context.Context, _ func(thread.DiagnosticResponse)) error {
			<-ctx.Done()
			time.Sleep(time.Second) // a slow end
			return ctx.Err()
		}}
		b := newBench(t, tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, ok, err := b.Fetch(t.Context(), home, false); ok || err != nil {
				t.Errorf("a caller during Close: %v, %v", ok, err)
			}
		})
		synctest.Wait()
		start := time.Now()
		short, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		if err := b.Close(short); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 300*time.Millisecond {
			t.Errorf("Close within its context: %v after %s", err, time.Since(start))
		}
		if err := b.Close(t.Context()); err != nil || time.Since(start) != time.Second {
			t.Errorf("Close: %v after %s", err, time.Since(start))
		}
		if tr.active.Load() != 0 {
			t.Error("Close left a query running")
		}
		wg.Wait()
		if err := b.Close(t.Context()); err != nil {
			t.Error(err)
		}
		b.RefreshAll(true)
		b.announce("BBBBBBBBBBBBBBBB", home, day, "fd00::2")
		if _, ok, err := b.Fetch(t.Context(), home, true); ok || err != nil {
			t.Errorf("fetch after Close: %v, %v", ok, err)
		}
		if o, q := tr.counts(); o != 1 || q != 1 || len(b.told()) != 0 {
			t.Errorf("%d opened, %d queried, told %+v", o, q, b.told())
		}
	})
}
