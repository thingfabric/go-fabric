// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import "thingfabric.dev/go-fabric/thread/netdiag"

// ThreadDiagnosticsConfig configures the diagnostics of the Thread networks
// whose border routers the controller sees ([Config].ThreadDiagnostics).
type ThreadDiagnosticsConfig struct {
	// Transports are the ways to ask a border router, the preferred one
	// first; none leaves the controller without the service, and no border
	// router gets a request. otbr.DiagnosticsTransport asks the REST API of
	// an OpenThread Border Router.
	Transports []ThreadDiagnosticsTransport
}

// ThreadDiagnostics collects the diagnostics of the Thread networks whose
// border routers are in [Controller.BorderRouters]. Nil without a transport
// in [ThreadDiagnosticsConfig], when the registry is disabled and once Close
// has begun; the service's methods are safe on nil.
func (c *Controller) ThreadDiagnostics() *ThreadDiagnostics {
	if _, ok := c.open(); !ok {
		return nil
	}
	return c.threadDiag
}

// openThreadDiagnostics starts the service on the registry, if there is one.
func (c *Controller) openThreadDiagnostics(cfg Config, clk Clock) {
	c.threadDiag = netdiag.New(netdiag.Config{Registry: c.brs, Transports: cfg.ThreadDiagnostics.Transports, Clock: clk, Logger: c.log})
}
