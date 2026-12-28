// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package otbr

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/thread"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
	"thingfabric.dev/go-fabric/thread/netdiag"
)

const (
	// transportProbeTimeout bounds each request of a probe: the default of
	// matterjs-server
	// packages/ws-controller/src/controller/ThreadDiagnosticsService.ts:167 at
	// 9df552b.
	transportProbeTimeout = 3 * time.Second
	// maxProbes is how many addresses are probed at once, maxAddresses how
	// many of one border router. netdiag opens four border routers at
	// once, so the last of their probes ends within 36 s: three requests of
	// 3 s each, sixteen addresses, four at a time.
	maxProbes    = 4
	maxAddresses = 4
)

// DiagnosticsConfig configures [DiagnosticsTransport]; the zero value is one
// for border routers on the default port of the networks this host is in.
type DiagnosticsConfig struct {
	// Port is the REST port of every border router; 0 is [DefaultPort].
	// DNS-SD does not announce it.
	Port int
	// AllowAddress reports whether a border router's address may be
	// connected to; nil is [OnLink]. The addresses come from DNS-SD, where
	// any host of the link announces what it likes.
	AllowAddress func(netip.Addr) bool
	// Clock is the system clock when nil.
	Clock clock.Clock
	// Logger is slog.Default when nil.
	Logger *slog.Logger
}

// DiagnosticsTransport asks border routers for diagnostics over their REST
// API. A host that hands it to thread/netdiag switches on requests to the
// border routers DNS-SD announces: each is probed with GET requests on the
// configured port, and the ones that answer like an OpenThread Border Router
// are sent those of [Client.CollectDiagnostics].
//
// A connection goes to an address the configuration allows and to nothing
// else: it uses no proxy, follows no redirect and resolves no name.
func DiagnosticsTransport(cfg DiagnosticsConfig) netdiag.Transport {
	t := &diagnosticsTransport{cfg: cfg, probes: make(chan struct{}, maxProbes)}
	if t.cfg.AllowAddress == nil {
		t.cfg.AllowAddress = OnLink
	}
	dialer := net.Dialer{Control: t.control}
	t.http = &http.Client{
		CheckRedirect: refuseRedirect,
		// Proxy stays nil: the environment's proxy would connect to an
		// address this one refuses.
		Transport: &http.Transport{DialContext: dialer.DialContext, IdleConnTimeout: 30 * time.Second},
	}
	return t
}

type diagnosticsTransport struct {
	cfg    DiagnosticsConfig
	http   *http.Client
	probes chan struct{} // holds a token per probe that runs
}

// control checks the address of every connection where it is made, so no way
// to a border router leads past the policy.
func (t *diagnosticsTransport) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if !t.cfg.AllowAddress(ap.Addr()) {
		return fmt.Errorf("otbr: %s is not an address to connect to", ap.Addr())
	}
	return nil
}

// Open implements [netdiag.Transport]: the border router's addresses are
// probed at once and the first that answers like an OTBR with diagnostics is
// taken.
func (t *diagnosticsTransport) Open(ctx context.Context, br brdiscovery.Entry) (netdiag.Source, bool, error) {
	addresses := slices.DeleteFunc(slices.Clone(br.Addresses), func(a netip.Addr) bool { return !t.cfg.AllowAddress(a) })
	addresses = addresses[:min(len(addresses), maxAddresses)]
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	found := make(chan *restSource)
	for _, a := range addresses {
		go func() { found <- t.probe(ctx, a) }()
	}
	var first *restSource
	for range addresses {
		if s := <-found; s != nil && first == nil {
			first = s
			cancel()
		}
	}
	if first == nil {
		return nil, false, ctx.Err()
	}
	return first, true, nil
}

// probe is the border router at a, nil when it has no diagnostics to offer.
func (t *diagnosticsTransport) probe(ctx context.Context, a netip.Addr) *restSource {
	select {
	case t.probes <- struct{}{}:
		defer func() { <-t.probes }()
	case <-ctx.Done():
		return nil
	}
	cfg := Config{Host: a.String(), Port: t.cfg.Port, Timeout: transportProbeTimeout, HTTPClient: t.http, Clock: t.cfg.Clock, Logger: t.cfg.Logger}
	capability, ok, err := Probe(ctx, cfg)
	if err != nil || !ok || capability.DiagnosticsAPI == DiagnosticsAPINone {
		return nil
	}
	cfg.Timeout = DefaultTimeout
	client, err := NewClient(cfg)
	if err != nil {
		return nil
	}
	return &restSource{client: client, capability: capability}
}

// restSource is a probed border router.
type restSource struct {
	client     *Client
	capability Capability
}

func (s *restSource) Kind() netdiag.Kind { return netdiag.KindOTBRREST }

func (s *restSource) ExtPANID() []byte { return s.capability.ExtPANID }

// Query implements [netdiag.Source]. The REST API has the nodes only when all
// were asked, so they arrive together.
func (s *restSource) Query(ctx context.Context, node func(thread.DiagnosticResponse)) error {
	nodes, err := s.client.CollectDiagnostics(ctx, s.capability.DiagnosticsAPI)
	if err != nil {
		return err
	}
	for i := range nodes {
		node(nodes[i])
	}
	return nil
}

// OnLink reports whether a is an address on one of this host's networks: one
// a prefix of its interfaces contains, or an IPv6 link-local address with its
// zone. The loopback, unspecified and multicast addresses never are. An IPv4
// address in IPv6 form is judged as the IPv4 address.
//
// This host's own addresses on those networks are among them, so that a border
// router on the same machine can be asked. Any host on the link can therefore
// have this one send the requests of [DiagnosticsTransport] to a service of its
// own that listens there on the REST port; an AllowAddress of the host's own
// refuses that.
func OnLink(a netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	var prefixes []netip.Prefix
	for _, addr := range addrs {
		if p, err := netip.ParsePrefix(addr.String()); err == nil {
			prefixes = append(prefixes, p)
		}
	}
	return onLink(a, prefixes)
}

func onLink(a netip.Addr, prefixes []netip.Prefix) bool {
	a = a.Unmap()
	switch {
	case !a.IsValid(), a.IsLoopback(), a.IsUnspecified(), a.IsMulticast():
		return false
	case a.Is6() && a.IsLinkLocalUnicast():
		return a.Zone() != ""
	}
	return slices.ContainsFunc(prefixes, func(p netip.Prefix) bool { return p.Contains(a) })
}
