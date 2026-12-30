// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package destguard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// TestPublicDestination: the guard's address classes — loopback, private,
// link-local, unspecified and multicast refused, in IPv4, IPv6 and
// IPv4-mapped IPv6 form; a public address admitted.
func TestPublicDestination(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		addr   string
		public bool
	}{
		{"127.0.0.1", false},
		{"127.1.2.3", false},
		{"::1", false},
		{"10.1.2.3", false},
		{"172.16.0.1", false},
		{"192.168.1.1", false},
		{"fc00::1", false},
		{"fd12:3456::1", false},
		{"169.254.169.254", false},
		{"fe80::1", false},
		{"fe80::1%lo0", false},
		{"0.0.0.0", false},
		{"::", false},
		{"224.0.0.251", false},
		{"239.1.2.3", false},
		{"ff02::fb", false},
		{"ff01::1", false},
		{"ff0e::1", false},
		{"::ffff:127.0.0.1", false},
		{"::ffff:10.0.0.1", false},
		{"::ffff:169.254.0.1", false},
		{"::ffff:0.0.0.0", false},
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"2001:4860:4860::8888", true},
		{"::ffff:8.8.8.8", true},
		{"172.32.0.1", true},
	} {
		if got := public(netip.MustParseAddr(c.addr)); got != c.public {
			t.Errorf("public(%s) = %v, want %v", c.addr, got, c.public)
		}
	}
	if public(netip.Addr{}) {
		t.Error("the zero Addr is public")
	}
}

// TestIPv4Legacy: the inet_aton-style spellings and what they are (a
// leading 0 read as octal; read as decimal where octal is off); names
// and malformed forms are no address.
func TestIPv4Legacy(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]string{
		"2130706433": "127.0.0.1", "0x7f000001": "127.0.0.1", "0x7f.0.0.1": "127.0.0.1", "0177.0.0.1": "127.0.0.1",
		"127.1": "127.0.0.1", "10.1": "10.0.0.1", "010.0.0.1": "8.0.0.1", "192.168.257": "192.168.1.1", "0x": "0.0.0.0",
		"1.2.3.4": "1.2.3.4", "0": "0.0.0.0",
	} {
		if a, ok := ipv4Legacy(host, true); !ok || a.String() != want {
			t.Errorf("ipv4Legacy(%q) = %v, %v; want %s", host, a, ok, want)
		}
	}
	if a, ok := ipv4Legacy("010.0.0.1", false); !ok || a.String() != "10.0.0.1" {
		t.Errorf("ipv4Legacy(010.0.0.1) read as decimal = %v, %v; want 10.0.0.1", a, ok)
	}
	for _, host := range []string{"crl.example", "999.0.0.1", "1.2.3.4.5", "08.0.0.1", "0x1g", "4294967296", "1.16777216", "", "127..1", "+1", "0x-1", "1_0"} {
		if a, ok := ipv4Legacy(host, true); ok {
			t.Errorf("ipv4Legacy(%q) = %v; want no address", host, a)
		}
	}
}

// TestConnectTargetRefusesAnUnmappedHost: a host net/http could not map
// to ASCII reaches the CONNECT hook as it was written and is refused
// there, whatever a proxy would make of it.
func TestConnectTargetRefusesAnUnmappedHost(t *testing.T) {
	t.Parallel()
	g := &guard{}
	for _, target := range []string{
		"127.0.0.1\u200d:443",
		"10.0.0.1\u200c:443",
		"\uff11\uff12\uff17.\uff10.\uff10.\uff11\u200d:443",
		"\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54\u200d:443",
		"169.254.169.254\u200d:443",
	} {
		if _, err := g.connectTarget(context.Background(), nil, target); !errors.Is(err, ErrRefused) {
			t.Errorf("connectTarget(%q) = %v, want ErrRefused", target, err)
		}
	}
	if _, err := g.connectTarget(context.Background(), nil, "xn--bcher-kva.example:443"); err != nil {
		t.Errorf("connectTarget(xn-- name) = %v, want nil", err)
	}
}

// TestGuardDropsTheHostsDots: a host is judged without its leading and
// trailing dots, so a dotted spelling of localhost or of a refused
// literal is refused as the plain one is.
func TestGuardDropsTheHostsDots(t *testing.T) {
	t.Parallel()
	g := &guard{}
	for _, host := range []string{".localhost", "..localhost", "localhost..", ".LOCALHOST.", ".127.0.0.1", "10.0.0.1.."} {
		if err := g.refusedHostPort(host, "443"); !errors.Is(err, ErrRefused) {
			t.Errorf("%q: %v, want ErrRefused", host, err)
		}
	}
	for _, host := range []string{"crl.example", ".crl.example", "foo.localhost"} {
		if err := g.refusedHostPort(host, "443"); err != nil {
			t.Errorf("%q: %v, want a name", host, err)
		}
	}
}

// TestProxyRecordGoesWithARetryWithoutProxy: the proxy recorded for a request goes when a retry of
// it is answered with no proxy.
func TestProxyRecordGoesWithARetryWithoutProxy(t *testing.T) {
	t.Parallel()
	answers := []*url.URL{{Scheme: "http", Host: "proxy.example:3128"}, nil}
	g := &guard{proxy: func(*http.Request) (*url.URL, error) {
		p := answers[0]
		answers = answers[1:]
		return p, nil
	}}
	d := &proxyDial{}
	req, err := http.NewRequestWithContext(context.WithValue(t.Context(), proxyDialKey{}, d), http.MethodGet, "http://crl.example/x", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := g.proxyFor(req); err != nil {
			t.Fatal(err)
		}
	}
	if a := d.addr.Load(); a != nil {
		t.Fatalf("recorded %q after a nil answer, want nothing", *a)
	}
}

// TestClientReachesAdmittedAddressesOnly drives a guarded client: a server on
// loopback is not dialled, one the test admits is, and a redirect from it to a
// refused address ends there. The spellings of a refused address are refused
// before a dial or the hand-over to a proxy.
func TestClientReachesAdmittedAddressesOnly(t *testing.T) {
	t.Parallel()
	var refusedHits atomic.Int32
	refused := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { refusedHits.Add(1) }))
	t.Cleanup(refused.Close)
	admitted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/away":
			http.Redirect(w, r, refused.URL, http.StatusFound)
		}
	}))
	t.Cleanup(admitted.Close)
	own := netip.MustParseAddrPort(admitted.Listener.Addr().String())
	direct := New(Config{
		Admit: func(ap netip.AddrPort) bool { return ap == own },
		Proxy: func(*http.Request) (*url.URL, error) { return nil, nil },
	})
	get := func(c *http.Client, u string) error {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	if err := get(direct, admitted.URL+"/image"); err != nil {
		t.Errorf("the admitted server: %v", err)
	}
	if err := get(direct, admitted.URL+"/loop"); err == nil || !strings.Contains(err.Error(), "10 redirects") {
		t.Errorf("an endless redirect: %v, want it to end after ten", err)
	}
	proxied := New(Config{Proxy: func(*http.Request) (*url.URL, error) { return url.Parse(refused.URL) }})
	for name, tc := range map[string]struct {
		c *http.Client
		u string
	}{
		"loopback":                       {direct, refused.URL},
		"loopback with Default":          {Default(), refused.URL},
		"a redirect to loopback":         {direct, admitted.URL + "/away"},
		"loopback behind a proxy":        {proxied, "http://127.1/"},
		"a private address for a tunnel": {proxied, "https://10.0.0.1/"},
		"a name outside ASCII":           {proxied, "http://\uff43\uff52\uff4c.example/"},
	} {
		if err := get(tc.c, tc.u); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v, want ErrRefused", name, err)
		}
	}
	if n := refusedHits.Load(); n != 0 {
		t.Errorf("%d requests reached the refused server", n)
	}
	// The proxy itself may stand anywhere: the dial to it is not judged.
	if err := get(proxied, "http://crl.example/x"); err != nil || refusedHits.Load() != 1 {
		t.Errorf("a name through the proxy: %v, %d requests", err, refusedHits.Load())
	}
}
