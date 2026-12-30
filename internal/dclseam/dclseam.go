// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package dclseam carries the one-way seam through which the commissioner's
// ledger machinery in controller/dcl reaches the internals of the ledger
// client in package dcl: the guarded client of a ledger-named download, the
// client of a host-configured request and, for the tests of the CRL and
// GitHub downloads, the test seam of the destination guard, which is
// internal/destguard's. The bound on an answer's size is a plain value both
// packages read here, and so is the check of the URLs a vendor wrote ([WebURL]).
//
// Direction of the edge: package dcl installs the hooks below from its init;
// package controller/dcl reads them. It mirrors
// [thingfabric.dev/go-fabric/internal/bridgeseam] and exists for the same
// reason: the ledger client moved to the role-neutral package dcl, while the
// CRL download of the revocation check and the GitHub development-certificate
// fallback stayed with the commissioner. Both download what a ledger record
// names and must do so through the one destination guard dcl owns. Exporting
// that client from dcl.Client would make it a production affordance every
// consumer sees, and copying the guard would leave two of a security check.
//
// The seam is module-internal, so it cannot become a consumer-visible
// surface.
package dclseam

import (
	"net/http"

	"thingfabric.dev/go-fabric/internal/destguard"
)

// MaxResponseBody bounds a ledger or GitHub answer the ledger client
// reads; the GitHub fallback's answers share it.
const MaxResponseBody = 16 << 20

// Client is the view of a *dcl.Client.
type Client interface {
	// LedgerURLClient returns the client of the download of a URL a
	// ledger record names: the host's HTTPClient, else the
	// destination-guarded client unless AllowPrivateDestinations, each
	// refusing a redirect away from https. A nil *dcl.Client gets the
	// module's guarded client.
	LedgerURLClient() *http.Client
	// HTTPClient returns the client of a request to a URL the host
	// configured: its HTTPClient, else http.DefaultClient, each
	// refusing a redirect away from https.
	HTTPClient() *http.Client
	// SetTestGuard gives the client a destination guard built from cfg in
	// place of the module's, for a test of a ledger-named download. The
	// *dcl.Client must not be nil. Production code does not call it.
	SetTestGuard(cfg destguard.Config)
}

// Of returns the view of c, a *dcl.Client (nil allowed where the view's
// method says so). The client is threaded through as any because this
// package must not import dcl: dcl imports this one to install the
// resolver, and the reverse edge would close an import cycle. Form R: the
// resolver asserts once, and anything that is not a *dcl.Client panics in
// it — a build defect, which never yields an unguarded client. Set by dcl's
// init; nil until that package is linked.
var Of func(c any) Client
