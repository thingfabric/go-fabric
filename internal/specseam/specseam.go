// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package specseam carries the one-way seam through which a cluster
// server built on a cluster/specserver Server keeps its own copy of a stored
// attribute in step with the store before the change listeners are told:
// a listener, and whatever it wakes, then reads through the server's own
// accessor the state it is told about (PR 1 review M1, decision 682: the
// camera servers' session tables).
//
// Direction of the edge: package cluster/specserver installs the hook from
// its init; the servers of the cluster tree call it. A store-callback on
// cluster/specserver's public Server would be a production affordance every
// consumer sees; the seam is module-internal, so it cannot become a
// consumer-visible surface.
//
// A host set of several stores, told once, is public: the Server's Begin
// and its Tx. The stored step is not: under a Tx, a store made while a
// controller write's commit is open joins that commit, which tells it
// from the write's goroutine before the caller's own copy followed
// (cluster/specserver tx_stored_order_test.go).
package specseam

// SetAttributesStored is func(server *specserver.Server, origin
// contract.Origin, patch specserver.Patch, stored func()) error, in form V:
// held as any because cluster/specserver imports this package to install
// it, its function type asserted once by each consumer at its own package
// initialisation. It is the server's SetAttributesFrom(origin, patch) with
// stored, when not nil, run once the values are stored and before any
// change listener is told; a Set the server refuses runs nothing. stored
// runs under the server's lock — in the hold that stores the values and
// queues their notification, so the order holds for a Set that joins an
// open controller write's commit too — and must not call the server. Set
// by cluster/specserver's init; nil until that package is linked.
var SetAttributesStored any
