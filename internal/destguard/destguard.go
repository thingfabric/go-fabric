// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package destguard is the HTTP client of a download whose URL somebody else
// named: a record of the ledger, an answer of the GitHub API, an OTA provider.
// It connects to public addresses only. A loopback, private, link-local,
// unspecified or multicast address (IPv4, IPv6, IPv4-mapped) is refused when it
// is dialled, after the name is resolved, for the URL and for every redirect
// hop. Only those five classes are refused, not the other special-use ranges
// such as 100.64.0.0/10, 64:ff9b::/96 or 2002::/16.
//
// The environment's proxy stays in use: a URL whose host is localhost or such an
// address is refused before the hand-over, in every spelling net/http or an
// inet_aton-style parser takes, and a host name is the proxy's to resolve.
//
// The callers add what is theirs, such as the schemes a redirect may lead to
// (dcl's downloadClient, the OTA requestor of cluster/core).
package destguard

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// ErrRefused is a request refused by the guard: the address it would connect
// to, or the host its URL names, is not public. A refusal wraps it; test with
// errors.Is.
var ErrRefused = errors.New("destination refused")

// Config configures a guarded client. Its zero value is the module's guard;
// every field is a test seam.
type Config struct {
	// Resolver resolves the names; nil is net.DefaultResolver.
	Resolver *net.Resolver
	// Admit, when it reports true, admits an address the guard refuses.
	Admit func(netip.AddrPort) bool
	// Proxy is the transport's proxy; nil is http.ProxyFromEnvironment.
	Proxy func(*http.Request) (*url.URL, error)
	// TLS is the transport's TLS configuration; nil is net/http's.
	TLS *tls.Config
}

// public reports whether a guarded client may connect to a: not loopback, private, link-local, unspecified or multicast, an
// IPv4-mapped IPv6 address judged as its IPv4 address.
func public(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() && !a.IsLoopback() && !a.IsPrivate() && !a.IsLinkLocalUnicast() &&
		!a.IsLinkLocalMulticast() && !a.IsInterfaceLocalMulticast() && !a.IsMulticast() && !a.IsUnspecified()
}

// guard refuses, at the dial, an address that is not public,
// and before the hand-over to a proxy or the dial, a URL whose host is
// localhost or such an address; the dial to the proxy a request was
// handed is not checked — that request's, and no other dial to the same
// address.
type guard struct {
	admit func(netip.AddrPort) bool
	proxy func(*http.Request) (*url.URL, error)
}

// proxyDialKey is the request context's key of its proxyDial.
type proxyDialKey struct{}

// ModuleRequestKey marks proxyDialKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (proxyDialKey) ModuleRequestKey() {}

// proxyDial is the dial address of the proxy one request was handed
// (proxyFor records it); the dial to exactly that address, under that
// request's context, is the one the guard does not check.
type proxyDial struct{ addr atomic.Pointer[string] }

// transport gives every request, each redirect hop included, its
// own proxyDial before the transport sees it.
type transport struct{ *http.Transport }

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.Transport.RoundTrip(req.WithContext(context.WithValue(req.Context(), proxyDialKey{}, &proxyDial{})))
}

// control is the dialer's Control: it sees the resolved address of
// every connection attempt, so a name that resolves to a refused address
// is refused whatever it resolved to before.
func (g *guard) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrRefused, address, err)
	}
	if g.admit != nil && g.admit(ap) {
		return nil
	}
	if !public(ap.Addr()) {
		return fmt.Errorf("%w: %s is not a public address (an HTTP client of the host's own reaches it)", ErrRefused, ap.Addr())
	}
	return nil
}

// refusedHost reports an error when u's host is localhost or an IP
// address the guard refuses (refusedHostPort) — the check a URL passes
// before the transport hands it to a proxy or dials it, and again on
// each redirect. A host with characters outside ASCII is judged as the
// transport sends it, in connectTarget (through a proxy) or control
// (dialled).
func (g *guard) refusedHost(u *url.URL) error {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
	}
	return g.refusedHostPort(u.Hostname(), port)
}

// refusedHostPort reports an error when host — lower-cased, its leading
// and trailing dots dropped — is localhost or an IPv4 or IPv6 address the guard refuses, an IPv4
// address in any spelling an inet_aton-style parser accepts included (ipv4Legacy). A part with a
// leading 0 is read both as octal, as inet_aton reads it, and as decimal, as a parser that knows no
// octal reads it; either reading in a refused class refuses the host. Any
// other host is a name: the dial checks the address it resolves to, or
// the proxy resolves it.
func (g *guard) refusedHostPort(host, port string) error {
	host = strings.Trim(strings.ToLower(host), ".")
	if host == "localhost" {
		return fmt.Errorf("%w: %s names localhost (an HTTP client of the host's own reaches it)", ErrRefused, host)
	}
	var readings []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		readings = append(readings, a)
	} else {
		if a, ok := ipv4Legacy(host, true); ok {
			readings = append(readings, a)
		}
		if a, ok := ipv4Legacy(host, false); ok {
			readings = append(readings, a)
		}
	}
	p, perr := strconv.ParseUint(port, 10, 16)
	for _, a := range readings {
		if perr == nil && g.admit != nil && g.admit(netip.AddrPortFrom(a, uint16(p))) {
			continue
		}
		if !public(a) {
			return fmt.Errorf("%w: %s (%s) is not a public address (an HTTP client of the host's own reaches it)", ErrRefused, host, a)
		}
	}
	return nil
}

// ipv4Legacy parses host as an IPv4 address in the spellings an
// inet_aton-style parser (a resolver, a proxy) accepts: one to four
// dot-separated parts, each decimal, octal with a leading 0 (decimal
// instead when octal is false) or hexadecimal with a leading 0x, the last
// part filling the bytes the parts before it leave (127.1 is 127.0.0.1,
// 2130706433 is the whole address).
func ipv4Legacy(host string, octal bool) (netip.Addr, bool) {
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return netip.Addr{}, false
	}
	vals := make([]uint64, len(parts))
	for k, p := range parts {
		base, digits := 10, p
		switch {
		case strings.HasPrefix(p, "0x"):
			base, digits = 16, p[2:]
			if digits == "" {
				digits = "0"
			}
		case octal && len(p) > 1 && p[0] == '0':
			base, digits = 8, p[1:]
		}
		if digits == "" || strings.ContainsAny(digits, "+-_") {
			return netip.Addr{}, false
		}
		v, err := strconv.ParseUint(digits, base, 32)
		if err != nil {
			return netip.Addr{}, false
		}
		vals[k] = v
	}
	last := len(vals) - 1
	var n uint64
	for k := range last {
		if vals[k] > 0xff {
			return netip.Addr{}, false
		}
		n |= vals[k] << (24 - 8*k)
	}
	if vals[last] >= 1<<(8*(4-last)) {
		return netip.Addr{}, false
	}
	n |= vals[last]
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(n)) //nolint:gosec // n < 1<<32: each part bounded above
	return netip.AddrFrom4(b), true
}

// connectTarget is the transport's GetProxyConnectHeader: it sees the
// target of a CONNECT as the transport writes it (canonicalAddr) before
// the proxy is asked, and refuses it as refusedHostPort does. net/http
// maps a host to ASCII where it can; a host it cannot map reaches here
// unmapped and is refused. proxyFor refuses a host outside ASCII before
// any proxy is asked, so this check is a second line.
func (g *guard) connectTarget(_ context.Context, _ *url.URL, target string) (http.Header, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrRefused, target, err)
	}
	if !isASCII(host) {
		return nil, fmt.Errorf("%w: %q: a host net/http could not map to ASCII", ErrRefused, host)
	}
	if err := g.refusedHostPort(host, port); err != nil {
		return nil, err
	}
	return nil, nil
}

// checkRedirect is the guarded client's redirect policy: a hop to a
// refused host is refused, and net/http's default limit of ten applies
func (g *guard) checkRedirect(req *http.Request, via []*http.Request) error {
	if err := g.refusedHost(req.URL); err != nil {
		return err
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// proxyFor is the transport's Proxy: it refuses a URL whose host the
// guard refuses (refusedHost), then returns the proxy the environment
// names for req and records its dial address in req's proxyDial, so that
// the dial to it for req is not checked. Through any proxy a host with
// characters outside ASCII is refused.
func (g *guard) proxyFor(req *http.Request) (*url.URL, error) {
	if err := g.refusedHost(req.URL); err != nil {
		return nil, err
	}
	p, err := g.proxy(req)
	if p != nil && !isASCII(req.URL.Hostname()) {
		return nil, fmt.Errorf("%w: %s through a proxy: a host outside ASCII is not handed to a proxy", ErrRefused, req.URL.Redacted())
	}
	d, _ := req.Context().Value(proxyDialKey{}).(*proxyDial)
	switch {
	case d == nil:
	case p == nil:
		// The latest answer is the one the dial follows (net/http asks
		// again on a retry of the request).
		d.addr.Store(nil)
	default:
		port := p.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443", "socks5": "1080", "socks5h": "1080"}[strings.ToLower(p.Scheme)]
		}
		addr := net.JoinHostPort(p.Hostname(), port)
		d.addr.Store(&addr)
	}
	return p, err
}

// New is a guarded client: net/http's default transport settings, with a
// dialer that refuses a non-public address.
func New(cfg Config) *http.Client {
	g := &guard{admit: cfg.Admit, proxy: cfg.Proxy}
	if g.proxy == nil {
		g.proxy = http.ProxyFromEnvironment
	}
	guarded := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Resolver: cfg.Resolver, Control: g.control}
	direct := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Resolver: cfg.Resolver}
	return &http.Client{CheckRedirect: g.checkRedirect, Transport: transport{&http.Transport{
		Proxy:                 g.proxyFor,
		GetProxyConnectHeader: g.connectTarget,
		// The dial's context carries the request's values, its proxyDial
		// among them: net/http retains them for the dial
		// (src/net/http/transport.go:1591-1596 at go1.27.4).
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if d, ok := ctx.Value(proxyDialKey{}).(*proxyDial); ok {
				if p := d.addr.Load(); p != nil && *p == addr {
					return direct.DialContext(ctx, network, addr)
				}
			}
			return guarded.DialContext(ctx, network, addr)
		},
		TLSClientConfig:       cfg.TLS,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}}}
}

// isASCII reports whether s has only ASCII characters.
func isASCII(s string) bool {
	for k := range len(s) {
		if s[k] >= 0x80 {
			return false
		}
	}
	return true
}

// Default is the module's guarded client, one for the process so that its
// connections are reused.
var Default = sync.OnceValue(func() *http.Client { return New(Config{}) })
