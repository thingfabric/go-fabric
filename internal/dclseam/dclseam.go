// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package dclseam carries the one-way seam through which the commissioner's
// ledger machinery in controller/dcl reaches the internals of the ledger
// client in package dcl: the guarded client of a ledger-named download, the
// client of a host-configured request and, for the tests of the CRL and
// GitHub downloads, the test seam of the destination guard. The bound on an
// answer's size, the guard's refusal and its configuration are plain values
// in internal/dclguard, which both packages import.
//
// Direction of the edge: package dcl installs the hooks below from its init;
// package controller/dcl reads them. It mirrors
// [thingfabric.dev/go-fabric/internal/bridgeseam] and exists for the same
// reason (review II, R3-api-3780, decision 577): the ledger client moved to
// the role-neutral package dcl (decision 553), while the CRL download of the
// revocation check and the GitHub development-certificate fallback stayed
// with the commissioner. Both download what a ledger record names and must do
// so through the one destination guard dcl owns. Exporting that client from
// dcl.Client would make it a production affordance every consumer sees, and
// copying the guard would leave two of a security check.
//
// The seam is module-internal, so it cannot become a consumer-visible
// surface.
package dclseam

import (
	"net/http"

	"thingfabric.dev/go-fabric/internal/dclguard"
)

// LedgerURLClient returns the client of the download of a URL a ledger
// record names, for the *dcl.Client c: the host's HTTPClient, else the
// destination-guarded client unless AllowPrivateDestinations, each refusing
// a redirect away from https. A nil *dcl.Client gets the module's guarded
// client.
//
// The client is threaded through as any because this package must not
// import dcl: dcl imports this one to install the hook, and the reverse edge
// would close an import cycle. Anything that is not a *dcl.Client is read as
// a nil one, so a wrong type gets the guarded client, never an unguarded one.
var LedgerURLClient func(c any) *http.Client

// HTTPClient returns the client of a request to a URL the host configured,
// for the *dcl.Client c: its HTTPClient, else http.DefaultClient. c must be a
// non-nil *dcl.Client.
var HTTPClient func(c any) *http.Client

// SetTestGuard gives the *dcl.Client c a destination guard built from cfg (a dclguard.GuardConfig) in
// place of the module's, for a test of a ledger-named download. It reports
// false when c is not a non-nil *dcl.Client. Production code does not call
// it.
var SetTestGuard func(c any, cfg dclguard.GuardConfig) bool
