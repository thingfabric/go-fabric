// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package changetx is the call-scoped collector of one host set: the
// notifications a cluster server's SetAttributes makes while it applies
// one host set are collected in a [Tx] the call created on its own stack
// and passed to the setters it calls, and told once when the call closes
// it — one [contract.Change] to the change listeners, then one to the
// report listeners — so the bridge, which advances a cluster's
// DataVersion once per Change, advances it once for the set. It mirrors
// a matter.js transaction: one Endpoint.set is one act, one transaction,
// one commit, one version advance per behavior
// (packages/node/src/endpoint/Endpoint.ts:260-299 at 2fc8945be).
//
// The collector is explicit, not ambient: only what a setter tells the
// [Tx] it was handed is collected. A notification the server makes
// meanwhile from anywhere else — a command, a timer, a controller's
// write, another host call — is told at once, as before; nothing on the
// server holds a window open.
//
// The package is module-internal: the collector is the servers' own
// mechanism. A server built on cluster/specserver's generic runtime
// reaches it through the public specserver.Tx, which binds a collector to
// its server; the module's hand-written servers with their own listener
// sets use it directly.
package changetx

import (
	"context"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// Notifier is the listener set a [Tx] tells: the server's
// cluster.AttributeChanges.
type Notifier interface {
	NotifyValues(ctx context.Context, origin contract.Origin, values []contract.AttributeValue, unstated ...datatype.AttributeID)
	ChangedValues(ctx context.Context, origin contract.Origin, values []contract.AttributeValue, unstated ...datatype.AttributeID)
	NotifyFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID)
	ChangedFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID)
	ReportFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID)
}

// Telling is how a server that keeps the order of its changes itself takes
// them from a specserver.Server: Lock is what orders its stores, and Add gets
// the telling of a change in the hold of Lock that stored it. It runs the
// telling later, under no lock, in the order it got them (internal/outbox).
type Telling struct {
	Lock sync.Locker
	Add  func(tell func())
}

// The stores of a specserver.Server for such a server (cluster/onoff): each
// advances the data version with the store, and hands the telling over instead
// of telling. cluster/specserver installs them from its init; this package
// cannot import it, so the types are in these comments.
var (
	// Set is func(*specserver.Server, context.Context, contract.Origin,
	// map[datatype.AttributeID]any, func(tell func())) error:
	// Server.SetAttributesFrom. The caller holds its lock.
	Set any
	// Write is func(*specserver.Server, context.Context,
	// datatype.AttributeID, any, Telling) ([]datatype.AttributeID, error):
	// Server.MatterWrite. It takes Telling.Lock for the store alone, not for
	// the veto and the Sink before it.
	Write any
	// Quiet is func(*specserver.Server, func(contract.Origin,
	// datatype.AttributeID, any, any) bool): the server's quieter attributes
	// go on the wire when the function says so of a change, from the old value
	// to the new one, and not by their throttle. It is called before the
	// server is served; the function runs in the hold that stores the change
	// and calls nothing of the server.
	Quiet any
)

// Tx is the collector of one host set, bound to the [Notifier] of the
// server whose set it is, and to the context of that set. [Begin] makes one that collects; [Now] one that
// tells every notification at once, the form a setter is handed outside a
// host set. A Tx is used by the call that made it; it is safe for
// concurrent use only so that a setter that wrongly kept it past the close
// cannot lose a notification: once closed, a Tx tells at once.
type Tx struct {
	n Notifier
	// ctx is the host set's, which [Tx.Close] tells what it collected
	// under; nil for a [Now] Tx.
	ctx context.Context

	// mu guards open, groups, before, keys and after.
	mu     sync.Mutex
	open   bool
	groups []group
	before []func()
	keys   []any
	after  []func()
}

// group is what a Tx collected of one origin: the changes for the change
// listeners and the ids for the report listeners.
type group struct {
	origin   contract.Origin
	changed  Values
	reported []datatype.AttributeID
}

// Begin is a Tx that collects what it is told until [Tx.Close], for the
// host set whose context is ctx: [Tx.Close] tells the listeners under it,
// whatever context a setter handed the collected notification. One host
// set is one call with one context, so every setter's is the set's.
func Begin(ctx context.Context, n Notifier) *Tx { return &Tx{n: n, ctx: ctx, open: true} }

// Now is a Tx that collects nothing: every notification is told to n at
// once, an [Tx.After] function runs at once, and [Tx.Close] does nothing.
func Now(n Notifier) *Tx { return &Tx{n: n} }

// Or is tx, or — when tx is nil, outside a host set — a [Now] Tx for n:
// the form a setter that takes a nil Tx outside a host set tells through.
func Or(tx *Tx, n Notifier) *Tx {
	if tx == nil {
		return Now(n)
	}
	return tx
}

// Collects reports whether t collects for n: it was made by [Begin] for
// n and is not closed yet. A nil Tx collects for nobody.
func (t *Tx) Collects(n Notifier) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.open && t.n == n
}

// NotifyValues tells the change and the report listeners of the changes in
// values and of the attributes unstated names, from origin
// (cluster.AttributeChanges.NotifyValues): collected while t is open — told
// under the set's context at [Tx.Close] —, at once under ctx otherwise.
func (t *Tx) NotifyValues(ctx context.Context, origin contract.Origin, values []contract.AttributeValue, unstated ...datatype.AttributeID) {
	if !t.collect(origin, values, unstated, true, true) {
		t.n.NotifyValues(ctx, origin, values, unstated...)
	}
}

// ChangedValues is [Tx.NotifyValues] for the change listeners alone — a
// quieter attribute's change, whose report waits for its throttle.
func (t *Tx) ChangedValues(ctx context.Context, origin contract.Origin, values []contract.AttributeValue, unstated ...datatype.AttributeID) {
	if !t.collect(origin, values, unstated, true, false) {
		t.n.ChangedValues(ctx, origin, values, unstated...)
	}
}

// NotifyFrom is [Tx.NotifyValues] without a value, for a server that does not
// state its values yet.
func (t *Tx) NotifyFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	if !t.collect(origin, nil, attrIDs, true, true) {
		t.n.NotifyFrom(ctx, origin, attrIDs...)
	}
}

// ChangedFrom is [Tx.ChangedValues] without a value, for a server that does
// not state its values yet.
func (t *Tx) ChangedFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	if !t.collect(origin, nil, attrIDs, true, false) {
		t.n.ChangedFrom(ctx, origin, attrIDs...)
	}
}

// ReportFrom tells the report listeners alone that attrIDs changed.
func (t *Tx) ReportFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	if !t.collect(origin, nil, attrIDs, false, true) {
		t.n.ReportFrom(ctx, origin, attrIDs...)
	}
}

// collect adds values and unstated to t's group of origin and reports true
// while t is open; false, collecting nothing, otherwise.
func (t *Tx) collect(origin contract.Origin, values []contract.AttributeValue, unstated []datatype.AttributeID, changes, reports bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.open {
		return false
	}
	if len(values)+len(unstated) == 0 {
		return true
	}
	i := slices.IndexFunc(t.groups, func(g group) bool { return g.origin == origin })
	if i < 0 {
		t.groups = append(t.groups, group{origin: origin})
		i = len(t.groups) - 1
	}
	if changes {
		t.groups[i].changed.Add(values, unstated)
	}
	if reports {
		for j := range values {
			t.groups[i].reported = append(t.groups[i].reported, values[j].ID)
		}
		t.groups[i].reported = append(t.groups[i].reported, unstated...)
	}
	return true
}

// Before runs fn once when t closes, before any listener is told — a
// server's data-version advance, which every listener must already see
// (specserver's storeWith invariant). A second Before with the same key
// is dropped: a server advances once per close. Outside an open Tx, fn
// runs at once.
func (t *Tx) Before(key any, fn func()) {
	t.mu.Lock()
	if !t.open {
		t.mu.Unlock()
		fn()
		return
	}
	defer t.mu.Unlock()
	if slices.Contains(t.keys, key) {
		return
	}
	t.keys = append(t.keys, key)
	t.before = append(t.before, fn)
}

// After runs fn when t closes, after the listeners were told — a quieter
// attribute's throttle, whose report must follow the change. Outside an
// open Tx, fn runs at once.
func (t *Tx) After(fn func()) {
	t.mu.Lock()
	if !t.open {
		t.mu.Unlock()
		fn()
		return
	}
	t.after = append(t.after, fn)
	t.mu.Unlock()
}

// Close tells what t collected, once, under the context of the set
// ([Begin]): the [Tx.Before] functions, then
// every origin's change listeners one [contract.Change] of the attributes
// collected for them — ascending, each once, from the first value replaced to
// the last one stored ([Values]) — in the order the origins
// first came, then every origin's report listeners one of theirs, then
// the [Tx.After] functions. Nothing collected tells nobody. A second
// Close, or one on a [Now] Tx, does nothing.
//
// A step that panics does not drop the steps after it: every step runs,
// and the first panic is raised again once all have. A listener's panic
// does not get here: cluster.AttributeChanges contains it.
func (t *Tx) Close() {
	t.mu.Lock()
	if !t.open {
		t.mu.Unlock()
		return
	}
	t.open = false
	groups, before, after := t.groups, t.before, t.after
	t.groups, t.before, t.after, t.keys = nil, nil, nil, nil
	t.mu.Unlock()

	steps := slices.Clone(before)
	for _, g := range groups {
		if values, unstated := g.changed.Lists(); len(values)+len(unstated) > 0 {
			steps = append(steps, func() { t.n.ChangedValues(t.ctx, g.origin, values, unstated...) })
		}
	}
	for _, g := range groups {
		if ids := sorted(g.reported); len(ids) > 0 {
			steps = append(steps, func() { t.n.ReportFrom(t.ctx, g.origin, ids...) })
		}
	}
	steps = append(steps, after...)
	var first any
	for _, step := range steps {
		if p := run(step); p != nil && first == nil {
			first = p
		}
	}
	if first != nil {
		panic(first)
	}
}

// run calls step and returns what it panicked with, nil when it returned.
func run(step func()) (recovered any) {
	defer func() { recovered = recover() }()
	step()
	return nil
}

// sorted is ids ascending, each once.
func sorted(ids []datatype.AttributeID) []datatype.AttributeID {
	return slices.Compact(slices.Sorted(slices.Values(ids)))
}
