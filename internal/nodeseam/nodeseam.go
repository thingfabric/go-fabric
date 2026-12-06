// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package nodeseam carries the one-way seams to a node's configuration
// that are not public API: fabrictest puts a node's client stack onto its
// in-memory network and its peer path, and the module's tests set the
// TESTING ONLY SpecificationVersion a node reports (phase 32).
//
// Direction of the edge: package node installs [UseClientListener] from
// its init; fabrictest reads it. node.Client names a bind address and a
// DNS-SD cache, which a host supplies; the socket itself is the node's own
// (udp.New), a kernel socket a site cannot carry. The seam hands the
// client stack a transport/udp.Listener over a socket of the site instead,
// as bridgeseam.UseListener does for the server socket, without a second
// exported way to build the stack.
package nodeseam

import (
	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/transport/udp"
)

// UseClientListener makes the node built from cfg (a *node.Config, as any:
// node imports this package to install the hook) open its client socket
// with open instead of udp.New. open is called once per client stack, at
// node.New; the client stack closes what it returns on Stop. Reports false
// when cfg is not a *node.Config or open is nil.
var UseClientListener func(cfg any, open func() (*udp.Listener, error)) bool

// UsePeerClient puts the client stack the node n (a *node.Node, as any)
// builds for its own peer path — when its configuration has no client
// stack — onto a site: names is the DNS-SD cache its peers are looked up
// in, and its socket is opened with open, or bound to listen when open is
// nil. Called after node.New, before the stack is built at its first use.
// Reports false when n is not a *node.Node.
var UsePeerClient func(n any, names *discovery.Names, listen string, open func() (*udp.Listener, error)) bool

// UseSpecificationVersion makes the node built from cfg (a *node.Config)
// report version as its BasicInformation SpecificationVersion instead of
// the release the module implements. TESTING ONLY: a test stands in for a
// node of an older release, as matter.js's IcdClientTest sets
// basicInformation.specificationVersion (IcdClientTest.ts:567-582 at
// db91886c). Reports false when cfg is not a *node.Config.
var UseSpecificationVersion func(cfg any, version uint32) bool
