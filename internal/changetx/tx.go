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
// [Tx] it was handed is part of the set. A change the server makes
// meanwhile from anywhere else — a command, a timer, a controller's
// write, another host call — is one of its own, told in the order of the
// stores ([Changes]).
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
	"thingfabric.dev/go-fabric/internal/outbox"
)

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
//
// A collector withholds and does not move: each store of the set has its place in
// the server's queue from the hold that made it, and what another goroutine
// stores behind it is told behind it, after the close. Stores of the set with
// nothing of another between them are one change; a set another goroutine stored
// into is told as the changes around the other's.
type Tx struct {
	c *Changes
	// ctx is the host set's, which [Tx.Close] tells what it collected
	// under; nil for a [Now] Tx.
	ctx context.Context //nolint:containedctx // the Tx lives on the stack of the call ctx belongs to
	// batch withholds the entries of the set until the close.
	batch outbox.Batch

	// mu guards open, last, before, keys and after. It is taken inside the
	// server's lock, and the queue's inside it.
	mu   sync.Mutex
	open bool
	// apart: every change is told on its own, under its own context.
	apart bool
	// last is the change queued last.
	last   *group
	before []func()
	keys   []any
	after  []func()
}

// group is one queued change of a Tx, which grows until the close or until
// something else is queued behind it: what the change listeners are told and the
// ids for the report listeners.
type group struct {
	t        *Tx
	origin   contract.Origin
	changed  Values
	reported []datatype.AttributeID
}

// Run tells the change listeners, then the report listeners.
func (g *group) Run() {
	if values, unstated := g.changed.Lists(); len(values)+len(unstated) > 0 {
		g.t.c.tell(g.t.ctx, notice{Change(g.origin, values, unstated), ChangeView})
	}
	if ids := sorted(g.reported); len(ids) > 0 {
		g.t.c.tell(g.t.ctx, notice{contract.Change{Attributes: ids, Origin: g.origin}, ReportView})
	}
}

// Begin is a Tx that collects what it is told until [Tx.Close], for the
// host set whose context is ctx: the listeners are told under it,
// whatever context a setter handed the collected notification. One host
// set is one call with one context, so every setter's is the set's. The caller
// defers the Close: the server's changes wait for it.
func Begin(ctx context.Context, n Notifier) *Tx { return &Tx{c: n.changes(), ctx: ctx, open: true} }

// Withhold is a Tx for changes that are not one act of the host — those stored
// while a controller's write is open: they wait for the close like a set's, each
// of its own origin and context, and none is part of another.
func Withhold(n Notifier) *Tx { return &Tx{c: n.changes(), open: true, apart: true} }

// Now is a Tx that collects nothing: every notification is told to n at
// once, and [Tx.Close] does nothing.
func Now(n Notifier) *Tx { return &Tx{c: n.changes()} }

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
	return t.open && t.c == n.changes()
}

// NotifyUnstated tells every listener that attrIDs changed, whose values the
// server does not know: withheld while t is open, at once otherwise. It needs no
// hold, because the listener reads them.
func (t *Tx) NotifyUnstated(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	t.tell(ctx, origin, BothViews, nil, sorted(attrIDs))
}

// ChangedUnstated is [Tx.NotifyUnstated] for the change listeners alone.
func (t *Tx) ChangedUnstated(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	t.tell(ctx, origin, ChangeView, nil, sorted(attrIDs))
}

// NotifyValues tells of the changes in values and of the attributes unstated
// names, in no hold: for a server that does not queue its changes where it stores
// them ([Tx.Lock]), so their order is not the stores'.
func (t *Tx) NotifyValues(ctx context.Context, origin contract.Origin, values []contract.AttributeValue, unstated ...datatype.AttributeID) {
	t.tell(ctx, origin, BothViews, values, unstated)
}

// ChangedValues is [Tx.NotifyValues] for the change listeners alone.
func (t *Tx) ChangedValues(ctx context.Context, origin contract.Origin, values []contract.AttributeValue, unstated ...datatype.AttributeID) {
	t.tell(ctx, origin, ChangeView, values, unstated)
}

// NotifyFrom is [Tx.NotifyValues] without a value, for a server that does not
// state its values yet.
func (t *Tx) NotifyFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	t.tell(ctx, origin, BothViews, nil, attrIDs)
}

// ChangedFrom is [Tx.ChangedValues] without a value, for a server that does
// not state its values yet.
func (t *Tx) ChangedFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	t.tell(ctx, origin, ChangeView, nil, attrIDs)
}

// ReportFrom tells the report listeners alone that attrIDs changed.
func (t *Tx) ReportFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	t.tell(ctx, origin, ReportView, nil, attrIDs)
}

func (t *Tx) tell(ctx context.Context, origin contract.Origin, view View, values []contract.AttributeValue, ids []datatype.AttributeID) {
	t.c.enter(ctx, t, origin, view, values, ids)
	t.c.queue.Deliver(false)
}

// collect queues the change withheld and reports true while t is open; false,
// queueing nothing, otherwise and for a nil t. It is part of the change queued
// last when that one is of the same origin and nothing another act queued is
// behind it.
func (t *Tx) collect(ctx context.Context, origin contract.Origin, view View, values []contract.AttributeValue, ids []datatype.AttributeID) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case !t.open:
		return false
	case t.apart:
		t.c.queue.AddCall(&single{t.c, ctx, notice{changeOf(origin, values, ids), view}}, &t.batch)
		return true
	}
	g := t.last
	fresh := g == nil || g.origin != origin || !t.c.queue.Extends(g, &t.batch)
	if fresh {
		g = &group{t: t, origin: origin}
		t.last = g
	}
	if view&ChangeView != 0 {
		g.changed.Add(values, ids)
	}
	if view&ReportView != 0 {
		for i := range values {
			g.reported = append(g.reported, values[i].ID)
		}
		g.reported = append(g.reported, ids...)
	}
	if fresh {
		t.c.queue.AddCall(g, &t.batch)
	}
	return true
}

// withhold queues call withheld and reports true while t is open.
func (t *Tx) withhold(call func()) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.open {
		t.c.queue.AddCall(outbox.Func(call), &t.batch)
	}
	return t.open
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
// attribute's throttle, whose report must follow the change — and outside an
// open Tx behind the changes queued so far. Its panic is logged and goes no
// further. In a hold, [Storing.Then] does it.
func (t *Tx) After(fn func()) {
	t.mu.Lock()
	if t.open {
		t.after = append(t.after, fn)
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	t.c.queue.Add(contained(fn))
	t.c.queue.Deliver(false)
}

// Close ends the set: it runs the [Tx.Before] functions, then lets go what the
// set queued — each change once to the change listeners, ascending, each
// attribute once, from the first value replaced to the last one stored
// ([Values]), then to the report listeners —, the [Tx.After] functions behind it,
// and tells it unless another goroutine is telling. Nothing collected tells
// nobody. A second Close, or one on a [Now] Tx, does nothing.
//
// A [Tx.Before] step that panics does not drop the steps after it: every step
// runs, and the first panic is raised again once all have. The panic of a
// listener, of [Storing.Then]'s call or of a [Tx.After] function does not get
// here: it is contained and logged where the call runs.
func (t *Tx) Close() {
	t.mu.Lock()
	if !t.open {
		t.mu.Unlock()
		return
	}
	t.open = false
	before := t.before
	for _, fn := range t.after {
		t.c.queue.AddCall(outbox.Func(contained(fn)), &t.batch)
	}
	t.last, t.before, t.after, t.keys = nil, nil, nil, nil
	t.mu.Unlock()

	var first any
	for _, step := range before {
		if p := run(step); p != nil && first == nil {
			first = p
		}
	}
	t.c.queue.ReleaseBatch(&t.batch)
	if p := run(func() { t.c.queue.Deliver(false) }); p != nil && first == nil {
		first = p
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

// sorted is ids ascending, each once; it may be ids.
func sorted(ids []datatype.AttributeID) []datatype.AttributeID {
	if len(ids) < 2 {
		return ids
	}
	return slices.Compact(slices.Sorted(slices.Values(ids)))
}
