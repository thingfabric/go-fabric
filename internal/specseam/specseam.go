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
// The second seam, [LeaveSessionTurn], lets a command handler that waits
// for something other than its own session's next message hand that
// session's turn on (decision 744: the WebRTC requestor's held signal).
// Package bridge installs it from its init; the servers call it. A public
// context function in im would be a production affordance every consumer
// sees for one server's wait.
//
// The third set — [Begin], [SetAttributesIn], [MarkChangedIn] and
// [MarkQuietChangedIn] — lets a server built on a Server collect one host
// set in a call-scoped internal/changetx collector (F-db91886c-10): the
// set's stores are told, and the Server's data version advanced, once,
// when the set closes the collector. A collector on the public Server
// would be a production affordance every consumer sees; the seam keeps it
// module-internal.
package specseam

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
)

// LeaveSessionTurn hands the turn of the session the message behind ctx
// arrived on to that session's next message, as the bridge's own handlers
// do before they wait for the peer (bridge/session_order.go): a handler
// that waits afterwards no longer holds up the session's other messages.
// A context without a turn releases nothing, and the release is
// idempotent. Set by bridge's init; nil until that package is linked.
var LeaveSessionTurn func(ctx context.Context)

// SetAttributesStored is server's (a *specserver.Server, threaded through
// as any because this package must not import cluster/specserver)
// SetAttributesFrom(origin, values) with stored, when not nil, run once
// the values are stored and before any change listener is told; a Set
// the server refuses runs nothing. stored runs under the server's lock —
// in the hold that stores the values and queues their notification, so
// the order holds for a Set that joins an open controller write's commit
// too — and must not call the server. A server that is not a
// *specserver.Server is an error. Set by cluster/specserver's init; nil
// until that package is linked.
var SetAttributesStored func(server any, origin contract.Origin, values map[datatype.AttributeID]any, stored func()) error

// Begin is a collector (changetx.Begin) for one host set of server (a
// *specserver.Server): it tells server's listeners when closed. A server
// that is not a *specserver.Server is a collector that tells nobody. Set
// by cluster/specserver's init; nil until that package is linked.
var Begin func(server any) *changetx.Tx

// SetAttributesIn is server's SetAttributesFrom(origin, values) as a part
// of the host set tx collects: stored now, told and advanced when tx
// closes. A nil tx, or one that collects for another server, is no host
// set: the Set is told at once. Set by cluster/specserver's init.
var SetAttributesIn func(server any, tx *changetx.Tx, origin contract.Origin, values map[datatype.AttributeID]any) error

// MarkChangedIn is server's MarkChanged(attrIDs...) as a part of the host
// set tx collects, as [SetAttributesIn]. Set by cluster/specserver's init.
var MarkChangedIn func(server any, tx *changetx.Tx, attrIDs ...datatype.AttributeID) error

// MarkQuietChangedIn is server's MarkQuietChanged(attrID) as a part of the
// host set tx collects, as [SetAttributesIn]. Set by cluster/specserver's
// init.
var MarkQuietChangedIn func(server any, tx *changetx.Tx, attrID datatype.AttributeID) error
