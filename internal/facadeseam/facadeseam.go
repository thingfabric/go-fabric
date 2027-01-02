// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package facadeseam carries the one-way seam through which the node
// facade reaches into the root servers and the bridge where no public
// method serves it: it lets the node deliver the owed fabric events
// OperationalCredentials' run-time rollback lands ([SetOwedFabricEvent]),
// tells the node of a fabric that stays after it was told to be leaving
// ([SetFabricStays]) and tells the bridge that the node drops a removed fabric's state
// ([OwnFabricState]). The node's handlers of the fabric-removed,
// fabric-updated, commissioning-complete and window-transition events are
// not here: the node registers them through the servers' public `On…`
// methods at construction, before a host can reach the servers, so they
// run first and a host's registration adds to them.
// Nor is its own ACL entry: it is AccessControl.EnsureEntry's, public.
//
// Direction of the edge: cluster/core and bridge install the setters from
// their init; package node calls them. The seam is module-internal, so the
// facade's slot is not a consumer-visible surface.
package facadeseam

// The setters, in form V: this package must not import cluster/core or
// bridge (each imports it to install its setter), so each is held as any
// and carries its function type in its comment; node asserts that type
// once, at its package initialisation, so a mismatch fails the first test
// that links it. Set by cluster/core's and bridge's init; nil until those
// packages are linked.
var (
	// SetOwedFabricEvent is func(*core.OperationalCredentials,
	// func(ctx context.Context, hooks, ack func(context.Context))): it
	// sets the facade's slot through which the server delivers an owed
	// fabric event at run time — the rollback a fail-safe's end lands: fn
	// runs hooks (the event's fabric hooks) and then ack, the event's
	// acknowledgement in the store, once whatever hooks handed on has run.
	// Without the slot the server runs hooks, then ack. The node's fn
	// queues ack behind the ObserveAsync hooks hooks queued, as it does
	// for the events it delivers at start. A nil fn empties the slot.
	SetOwedFabricEvent any
	// SetFabricStays is func(*core.OperationalCredentials,
	// func(fabricIndex datatype.FabricIndex)): it sets the function the
	// server calls when a removal whose OnFabricLeaving callbacks ran failed in
	// the store, so the fabric and its sessions stay. The node tells what the
	// flush of the leaving fabric kept silent. A nil fn empties the slot.
	SetFabricStays any
	// SetRollbackOwed is func(*core.OperationalCredentials,
	// func(retry func(ctx context.Context) (done bool))): it sets the function the
	// server calls when the store refused the rollback of a pending fabric. retry
	// tries it again, and while the store refuses calls the function again. The node
	// runs it on its clock. A nil fn empties the slot.
	SetRollbackOwed any
	// OwnFabricState is func(*bridge.Bridge): it tells the bridge that the
	// node drops the state of a removed fabric from every server itself
	// (contract.FabricScopedState): the bridge's own drop, which serves a
	// host without the node, then stands aside, so each server is asked
	// once.
	OwnFabricState any
)
