// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package otbr

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/thread"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
	"thingfabric.dev/go-fabric/thread/netdiag"
	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
)

func anyAddress(netip.Addr) bool { return true }

func at(addresses ...string) brdiscovery.Entry {
	e := brdiscovery.Entry{ExtAddress: "0011223344556601"}
	for _, a := range addresses {
		e.Addresses = append(e.Addresses, netip.MustParseAddr(a))
	}
	return e
}

// loopback is a transport that may connect to a test server at port.
func loopback(port int) *diagnosticsTransport {
	return DiagnosticsTransport(DiagnosticsConfig{Port: port, AllowAddress: anyAddress, Logger: slog.New(slog.DiscardHandler)}).(*diagnosticsTransport)
}

func portOf(srv *httptest.Server) int { return srv.Listener.Addr().(*net.TCPAddr).Port }

// TestDiagnosticsTransport runs both flavours through the transport's own HTTP
// client: the probe, the source's network, its nodes.
func TestDiagnosticsTransport(t *testing.T) {
	t.Parallel()
	dataset, err := hex.DecodeString(strings.TrimSpace(otbrtest.DatasetActiveHex))
	if err != nil {
		t.Fatal(err)
	}
	for flavour, camel := range map[string]bool{"legacy": false, "collection": true, "none": true} {
		t.Run(flavour, func(t *testing.T) {
			t.Parallel()
			srv := otbrtest.New(otbrtest.Options{Camel: camel, Diagnostics: flavour, Active: dataset})
			defer srv.Close()
			tr := loopback(srv.Port())
			defer tr.http.CloseIdleConnections()
			src, ok, err := tr.Open(t.Context(), at("127.0.0.1"))
			if err != nil || ok != (flavour != "none") {
				t.Fatalf("open: %v, %v", ok, err)
			}
			for _, r := range srv.Requests() {
				if r.Method != http.MethodGet {
					t.Errorf("a probe sent %s %s", r.Method, r.Path)
				}
			}
			if !ok {
				return
			}
			if src.Kind() != netdiag.KindOTBRREST || hexOf(src.ExtPANID()) != "1122334455667788" {
				t.Errorf("source %s of %x", src.Kind(), src.ExtPANID())
			}
			var nodes []uint16
			if err := src.Query(t.Context(), func(n thread.DiagnosticResponse) { nodes = append(nodes, *n.Rloc16) }); err != nil || len(nodes) != 5 {
				t.Errorf("nodes %v, %v", nodes, err)
			}
			srv.SetDown(true)
			if err := src.Query(t.Context(), nil); !errors.Is(err, netdiag.ErrProtocol) || errors.Is(err, netdiag.ErrUnreachable) {
				t.Errorf("an answer of 503: %v", err)
			}
			srv.Close()
			if err := src.Query(t.Context(), nil); !errors.Is(err, netdiag.ErrUnreachable) || errors.Is(err, netdiag.ErrProtocol) {
				t.Errorf("no answer: %v", err)
			}
		})
	}
}

// counting is a server that counts its requests.
func counting(t *testing.T, h http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func node(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, otbrtest.NodeCamel) }

// TestTransportConnectsOnlyWhereAllowed: the default policy keeps a border
// router that announces the loopback address from a request to this machine,
// and the connection itself is refused, not only the choice of the address.
func TestTransportConnectsOnlyWhereAllowed(t *testing.T) {
	t.Parallel()
	srv, requests := counting(t, node)
	tr := DiagnosticsTransport(DiagnosticsConfig{Port: portOf(srv)}).(*diagnosticsTransport)
	if _, ok, err := tr.Open(t.Context(), at("127.0.0.1", "::ffff:127.0.0.1")); ok || err != nil {
		t.Errorf("open: %v, %v", ok, err)
	}
	// Past the choice, as a policy that says otherwise by then.
	if src := tr.probe(t.Context(), netip.MustParseAddr("127.0.0.1")); src != nil {
		t.Error("connected to the loopback address")
	}
	c, err := NewClient(Config{Host: "127.0.0.1", Port: portOf(srv), HTTPClient: tr.http})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Node(t.Context()); err == nil || !strings.Contains(err.Error(), "not an address to connect to") {
		t.Errorf("the dial: %v", err)
	}
	if err := tr.control("tcp", "localhost:80", nil); err == nil {
		t.Error("an address that is a name was allowed")
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d requests", n)
	}
	if src := loopback(portOf(srv)).probe(t.Context(), netip.MustParseAddr("127.0.0.1")); src == nil || requests.Load() == 0 {
		t.Error("the control: an allowed address was not asked")
	}
}

// TestTransportPassesOverRefusedAddresses: the addresses that may not be
// connected to do not take the places of those that may.
func TestTransportPassesOverRefusedAddresses(t *testing.T) {
	t.Parallel()
	srv, _ := counting(t, node)
	tr := loopback(portOf(srv))
	tr.cfg.AllowAddress = netip.Addr.IsLoopback
	if _, ok, err := tr.Open(t.Context(), at("192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4", "127.0.0.1")); !ok || err != nil {
		t.Errorf("open: %v, %v", ok, err)
	}
}

// TestTransportUsesNoProxy: a proxy in the environment gets no request.
func TestTransportUsesNoProxy(t *testing.T) {
	proxy, asked := counting(t, node)
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "ALL_PROXY"} {
		t.Setenv(name, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	tr := loopback(1)
	// net/http reads the environment once per process and skips it for a
	// loopback address, so what counts is that the transport asks for none.
	if transport := tr.http.Transport.(*http.Transport); transport.Proxy != nil {
		t.Error("the transport asks for a proxy")
	}
	if _, ok, _ := tr.Open(t.Context(), at("127.0.0.1")); ok || asked.Load() != 0 {
		t.Errorf("%d requests at the proxy", asked.Load())
	}
}

// TestTransportFollowsNoRedirect: an answer that points elsewhere leads
// nowhere, neither for the probe nor for a collection.
func TestTransportFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	target, reached := counting(t, node)
	srv, _ := counting(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	})
	tr := loopback(portOf(srv))
	if _, ok, err := tr.Open(t.Context(), at("127.0.0.1")); ok || err != nil {
		t.Errorf("open: %v, %v", ok, err)
	}
	c, err := NewClient(Config{Host: "127.0.0.1", Port: portOf(srv), HTTPClient: tr.http})
	if err != nil {
		t.Fatal(err)
	}
	for _, api := range []DiagnosticsAPI{DiagnosticsAPILegacy, DiagnosticsAPICollection} {
		if _, err := c.CollectDiagnostics(t.Context(), api); err == nil {
			t.Errorf("%s: collected from a redirect", api)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("%d requests at the redirect's target", n)
	}
}

// TestTransportBoundsAnAnswer: a body past the limit is a failure.
func TestTransportBoundsAnAnswer(t *testing.T) {
	t.Parallel()
	var sent atomic.Int64
	srv, _ := counting(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/node" {
			node(w, r)
			return
		}
		blank := []byte(strings.Repeat(" ", 1<<16))
		_, _ = io.WriteString(w, "[")
		for range 1 << 10 {
			n, err := w.Write(blank)
			sent.Add(int64(n))
			if err != nil {
				return
			}
		}
		_, _ = io.WriteString(w, "]")
	})
	tr := loopback(portOf(srv))
	c, err := NewClient(Config{Host: "127.0.0.1", Port: portOf(srv), HTTPClient: tr.http})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CollectDiagnostics(t.Context(), DiagnosticsAPILegacy); !errors.Is(err, netdiag.ErrUnreachable) {
		t.Errorf("an answer of 64 MiB: %v", err)
	}
	if n := sent.Load(); n >= 1<<26 {
		t.Errorf("%d bytes were taken", n)
	}
}

// slowRoundTrip answers nothing until the request's context ends.
type slowRoundTrip struct {
	mu      sync.Mutex
	hosts   map[string]bool
	active  int
	most    int
	answers map[string]time.Duration // the host that answers, and after what
}

func (s *slowRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	if s.hosts == nil {
		s.hosts = map[string]bool{}
	}
	s.hosts[r.URL.Hostname()] = true
	s.active++
	s.most = max(s.most, s.active)
	after, answers := s.answers[r.URL.Hostname()]
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()
	if answers {
		select {
		case <-time.After(after):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		if r.URL.Path == "/node" {
			return respond(200, otbrtest.NodeCamel), nil
		}
		return respond(200, "[]"), nil
	}
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// TestTransportProbes: border routers that never answer cost a bounded number
// of requests and a bounded time; the first address to answer is taken; a
// caller that ends is an error, not a border router without an API.
func TestTransportProbes(t *testing.T) {
	t.Parallel()
	four := []string{"192.0.2.1", "192.0.2.2", "fd00::1", "fe80::1%eth0"}
	t.Run("silent", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			tr, rt := loopback(0), &slowRoundTrip{}
			tr.http.Transport = rt
			start := time.Now()
			var wg sync.WaitGroup
			for range 3 {
				wg.Go(func() {
					if _, ok, err := tr.Open(t.Context(), at(append(four, "fd00::5", "fd00::6")...)); ok || err != nil {
						t.Errorf("open: %v, %v", ok, err)
					}
				})
			}
			wg.Wait()
			if took := time.Since(start); rt.most != maxProbes || took != 3*transportProbeTimeout {
				t.Errorf("%d probes at once, %s", rt.most, took)
			}
			if len(rt.hosts) != 4 || !rt.hosts["fe80::1%eth0"] || rt.hosts["fd00::5"] {
				t.Errorf("asked %v", rt.hosts)
			}
		})
	})
	t.Run("one answers", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			tr, rt := loopback(0), &slowRoundTrip{answers: map[string]time.Duration{"fd00::1": time.Second, "192.0.2.2": 2500 * time.Millisecond}}
			tr.http.Transport = rt
			start := time.Now()
			src, ok, err := tr.Open(t.Context(), at(four...))
			if !ok || err != nil || src.(*restSource).client.BaseURL() != "http://[fd00::1]:8081" || time.Since(start) > 3*time.Second {
				t.Errorf("open: %+v, %v, %v after %s", src, ok, err, time.Since(start))
			}
		})
	})
	t.Run("ended", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			tr := loopback(0)
			tr.http.Transport = &slowRoundTrip{}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if _, ok, err := tr.Open(ctx, at(append(four, four...)...)); ok || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("open: %v, %v", ok, err)
			}
			for range maxProbes {
				tr.probes <- struct{}{}
			}
			if tr.probe(ctx, netip.MustParseAddr("192.0.2.1")) != nil {
				t.Error("a probe past the limit")
			}
		})
	})
}

// TestOnLink: the addresses a border router may have.
func TestOnLink(t *testing.T) {
	t.Parallel()
	prefixes := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/8"), netip.MustParsePrefix("::1/128"), netip.MustParsePrefix("192.0.2.7/24"),
		netip.MustParsePrefix("fd00:1::7/64"), netip.MustParsePrefix("fe80::7/64"),
	}
	for address, want := range map[string]bool{
		"192.0.2.9": true, "::ffff:192.0.2.9": true, "fd00:1::9": true, "fe80::9%eth0": true,
		"fe80::9": false, "198.51.100.1": false, "::ffff:198.51.100.1": false, "fd00:2::9": false, "2001:db8::1": false, "169.254.1.1": false,
		"127.0.0.1": false, "127.0.0.53": false, "::ffff:127.0.0.1": false, "::1": false, "0.0.0.0": false, "::": false,
		"224.0.0.251": false, "255.255.255.255": false, "ff02::fb%eth0": false,
	} {
		if got := onLink(netip.MustParseAddr(address), prefixes); got != want {
			t.Errorf("%s: %v, want %v", address, got, want)
		}
	}
	if onLink(netip.Addr{}, prefixes) {
		t.Error("the zero address is on-link")
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range addrs {
		p, err := netip.ParsePrefix(addr.String())
		if err != nil {
			t.Fatal(err)
		}
		if a := p.Addr(); !a.IsLinkLocalUnicast() && OnLink(a) == a.IsLoopback() {
			t.Errorf("this host's own %s: %v", a, OnLink(a))
		}
	}
	if OnLink(netip.MustParseAddr("127.0.0.1")) {
		t.Error("the loopback address is on-link")
	}
}
