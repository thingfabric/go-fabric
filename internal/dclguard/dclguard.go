// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package dclguard holds what the ledger client in package dcl and the
// commissioner's downloads in controller/dcl share about the destination
// guard of a ledger-named download and the bound on an answer: plain
// values both import, so neither reads them through a seam (review II,
// decision 577: the CRL download and the GitHub fallback stayed with the
// commissioner, the guard with dcl).
//
// The guarded client itself stays in dcl and reaches controller/dcl
// through internal/dclseam: it needs the ledger client's unexported state.
package dclguard

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
)

// MaxResponseBody bounds a ledger or GitHub answer the ledger client
// reads; the GitHub fallback's answers share it.
const MaxResponseBody = 16 << 20

// ErrDestinationRefused is a ledger-named download refused by the
// destination guard: the address it would connect to, or the host its URL
// names, is not public. A refusal wraps it; test with errors.Is.
var ErrDestinationRefused = errors.New("dcl: destination refused")

// GuardConfig configures a destination guard. Its zero value is the
// module's guard; every field is a test seam.
type GuardConfig struct {
	// Resolver resolves the names; nil is net.DefaultResolver.
	Resolver *net.Resolver
	// Admit, when it reports true, admits an address the guard refuses.
	Admit func(netip.AddrPort) bool
	// Proxy is the transport's proxy; nil is http.ProxyFromEnvironment.
	Proxy func(*http.Request) (*url.URL, error)
	// TLS is the transport's TLS configuration; nil is net/http's.
	TLS *tls.Config
}
