// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"net/http"

	"thingfabric.dev/go-fabric/internal/dclguard"
	"thingfabric.dev/go-fabric/internal/dclseam"
)

// init installs the resolver of internal/dclseam, through which the
// commissioner's CRL download and GitHub fallback in controller/dcl reach
// this client's guarded download client (review II, R3-api-3780,
// decision 577).
func init() {
	//nolint:errcheck,forcetypeassert // a subject of another type is a build defect: the resolver panics, by design
	dclseam.Of = func(c any) dclseam.Client { return seamClient{c.(*Client)} }
}

// seamClient is the dclseam view of a ledger client.
type seamClient struct{ c *Client }

func (s seamClient) LedgerURLClient() *http.Client { return s.c.ledgerURLClient() }
func (s seamClient) HTTPClient() *http.Client      { return s.c.httpClient() }

func (s seamClient) SetTestGuard(cfg dclguard.GuardConfig) { s.c.guard = newGuardedClient(cfg) }
