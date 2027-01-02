// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetx

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/outbox"
)

// Changes are the listeners of one server's changes and the one queue its
// changes are told from, in the order they were stored. cluster.AttributeChanges
// is it with methods; here are functions, so that an embedding server exports
// none of them. The zero value is ready.
type Changes struct {
	// listeners are the change and the report listeners in one registration
	// order; a listener passes over the notices that are not for its view.
	listeners observe.ContextListeners[notice]
	queue     outbox.Queue
}

// Notifier is a *cluster.AttributeChanges, which embeds [Changes].
type Notifier interface{ changes() *Changes }

func (c *Changes) changes() *Changes { return c }

// View says which listeners a change is told to.
type View uint8

// The change listeners are the host's, the report listeners the wire's.
const (
	ChangeView View = 1 << iota
	ReportView
	BothViews = ChangeView | ReportView
)

// notice is one emission.
type notice struct {
	change contract.Change
	view   View
}

// Listen registers cb for the changes ([ChangeView]) or for the reports, which
// come without values.
func Listen(c *Changes, view View, cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	if cb == nil {
		return func() {}
	}
	lane := &outbox.Lane[told]{
		Listener: func(t told) { cb(t.ctx, t.change) },
		Patience: listenerPatience, Event: "attribute_changed", Fold: fold,
		Log: func(t told, f func(*slog.Logger)) { observe.Log(t.ctx, f) },
	}
	stop := c.listeners.Add(func(ctx context.Context, n notice) {
		if n.view&view == 0 {
			return
		}
		own := contract.Change{Attributes: slices.Clone(n.change.Attributes), Origin: n.change.Origin}
		if view == ChangeView {
			own.Values = slices.Clone(n.change.Values)
		}
		lane.Tell(told{ctx, own})
	})
	return func() {
		stop()
		lane.Close()
	}
}

// listenerPatience is how long a change waits for one listener before the next one,
// the wire's among them, and the changes behind it are told. It ends before the
// answer to the request that made the change stops waiting (endpoint's settleBound).
const listenerPatience = time.Second

// told is one change on its way to one listener.
type told struct {
	ctx    context.Context //nolint:containedctx // the change's, until it is told
	change contract.Change
}

// fold is one change of two in a row, from the values the first replaced to the ones
// the second stored; of two origins it is nobody's.
func fold(older, newer told) told {
	var v Values
	for _, c := range []contract.Change{older.change, newer.change} {
		v.Add(c.Values, unstatedOf(c))
	}
	origin := newer.change.Origin
	if older.change.Origin != origin {
		origin = contract.OriginUnknown
	}
	values, unstated := v.Lists()
	return told{newer.ctx, Change(origin, values, unstated)}
}

// unstatedOf are the attributes of c it states no value of.
func unstatedOf(c contract.Change) (ids []datatype.AttributeID) {
	for _, id := range c.Attributes {
		if !slices.ContainsFunc(c.Values, func(v contract.AttributeValue) bool { return v.ID == id }) {
			ids = append(ids, id)
		}
	}
	return ids
}

// Settle returns when every change queued before the call was told, or when ctx
// ended ([outbox.Queue.Await]).
func Settle(ctx context.Context, c *Changes) { c.queue.Await(ctx) }

// Lock takes l and returns its hold.
func Lock(c *Changes, l sync.Locker) *Storing {
	l.Lock()
	return &Storing{to: c, lock: l, owned: true}
}

// Locked is the hold of l, which the caller holds already.
func Locked(c *Changes, l sync.Locker) *Storing {
	assertHeld(l)
	return &Storing{to: c, lock: l}
}

// Pause keeps what is stored from being told until resume, which tells it unless
// another pause runs or another goroutine is telling
// (cluster.AttributeChanges.PauseChanges).
func Pause(c *Changes) (resume func()) {
	c.queue.Hold()
	return func() {
		c.queue.Release()
		c.queue.Deliver(false)
	}
}

// CallPort runs call, a host's port, inside a [Pause]
// (cluster.AttributeChanges.CallPort).
func CallPort(ctx context.Context, c *Changes, call func(ctx context.Context) error) error {
	ctx, end := hostcall.ForCommand(ctx, c)
	defer end()
	c.queue.OpenPort()
	defer c.queue.ClosePort()
	return call(ctx)
}

// Lock is [Lock] for a store of the host set of t: what the hold queues waits
// for [Tx.Close].
func (t *Tx) Lock(l sync.Locker) *Storing {
	st := Lock(t.c, l)
	st.tx = t
	return st
}

// Locked is [Locked] for a store of the host set of t.
func (t *Tx) Locked(l sync.Locker) *Storing {
	st := Locked(t.c, l)
	st.tx = t
	return st
}

// Tell queues a change of attrIDs in no hold and tells it: the listener that
// wants a value reads it.
func Tell(ctx context.Context, c *Changes, origin contract.Origin, view View, attrIDs []datatype.AttributeID) {
	c.enter(ctx, nil, origin, view, nil, sorted(attrIDs))
	c.queue.Deliver(false)
}

// enter queues one change: at once, or withheld by tx. One that does not come from
// the port that runs ([CallPort]) does not wait for it.
func (c *Changes) enter(ctx context.Context, tx *Tx, origin contract.Origin, view View, values []contract.AttributeValue, ids []datatype.AttributeID) {
	if len(values)+len(ids) == 0 {
		return
	}
	postpone(ctx, c)
	foreign := !hostcall.CameFrom(ctx, c)
	if tx.collect(ctx, origin, view, values, ids, foreign) {
		return
	}
	c.queue.AddCall(&single{c, ctx, notice{Change(origin, values, ids), view}}, nil, foreign)
}

// then queues call: at once, or withheld by tx.
func (c *Changes) then(tx *Tx, call func()) {
	call = contained(call)
	if !tx.withhold(call) {
		c.queue.Add(call)
	}
}

// contained is call with its panic logged, as a listener's is: it runs on
// whichever goroutine tells, a peer's request or a host's unrelated Set among
// them, and theirs is not the fault.
func contained(call func()) func() {
	return func() {
		observe.Contain(nil, "cluster.attribute_changes.follower_panic", "attribute_changed", call)
	}
}

// tell emits one change. A listener that panics is logged and the others still
// run (internal/observe, which strips the context's cancellation too): the line
// goes to the logger of the bridge that serves the server, which listens like
// every other, and to slog.Default() for a server nothing serves. matter.js's
// $Changed observers are contained and logged as well
// (packages/node/src/behavior/internal/ClusterDerivation.ts:271-275, OnlineEvent
// at packages/node/src/behavior/Events.ts:161-163, 2fc8945be).
func (c *Changes) tell(ctx context.Context, n notice) {
	c.listeners.Emit(ctx, nil, "cluster.attribute_changes.listener_panic", "attribute_changed", n)
}

// single is the queued telling of one change.
type single struct {
	c   *Changes
	ctx context.Context //nolint:containedctx // the change's, until it is told
	n   notice
}

func (s *single) Run() { s.c.tell(s.ctx, s.n) }

// Storing is one hold of the lock that orders a server's stores
// (cluster.AttributeChanges.Lock): the changes stored in it are queued through
// it, at the place of the store, and told after it. A change with values is told
// in no other way. It belongs to the goroutine that took it.
//
// In the hold: take the value an attribute has, store the new one, and give both
// to [Storing.NotifyValues], in the form MatterRead answers. What a server
// computes there and does after it — an event of the change, a follower, a
// throttle's look at the value — goes through [Storing.Then], so that it keeps
// its place behind the change. A data version the server keeps itself advances
// in the hold too, before the change is queued: another goroutine may tell the
// change as soon as the hold ends, and its report must not carry the version
// before it.
type Storing struct {
	to   *Changes
	tx   *Tx
	lock sync.Locker
	// owned: Unlock releases lock.
	owned, ended bool
}

// NotifyValues queues one change from origin for every listener, change and
// report listeners alike: of the attributes in values, with the values they were
// changed from and to, and of the attributes unstated names, whose values the
// server cannot state. They are one [contract.Change] in the order of the ids,
// whatever the order given. A change of nothing is none. values is the callee's
// from here on.
//
// ctx is the change's: each listener takes it without its cancellation and
// deadline, a nil ctx as [context.Background].
func (st *Storing) NotifyValues(ctx context.Context, origin contract.Origin, values []contract.AttributeValue, unstated ...datatype.AttributeID) {
	st.enter(ctx, origin, BothViews, values, unstated)
}

// ChangedValues is [Storing.NotifyValues] for the change listeners alone: a
// quieter attribute's change, which the host hears while its report waits for
// the throttle.
func (st *Storing) ChangedValues(ctx context.Context, origin contract.Origin, values []contract.AttributeValue, unstated ...datatype.AttributeID) {
	st.enter(ctx, origin, ChangeView, values, unstated)
}

// ReportFrom queues a report of attrIDs for the report listeners alone.
func (st *Storing) ReportFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID) {
	st.enter(ctx, origin, ReportView, nil, attrIDs)
}

func (st *Storing) enter(ctx context.Context, origin contract.Origin, view View, values []contract.AttributeValue, ids []datatype.AttributeID) {
	st.check()
	st.to.enter(ctx, st.tx, origin, view, values, sorted(ids))
}

// Then queues call behind what the hold queued so far. It runs after the hold
// with no lock of the seam held, and may run on another goroutine: one that
// tells an earlier change already. So a panic of it is logged and goes no
// further, as a listener's.
func (st *Storing) Then(call func()) {
	st.check()
	st.to.then(st.tx, call)
}

// Unlock ends the hold: it releases the lock [Lock] took — the holder of
// a lock given to [Locked] releases that one itself — and then tells what is
// queued, unless another goroutine is telling, which then tells this too. It
// tells nothing while the changes are paused ([Pause]), and
// never waits for a telling, so a listener may set the server, or one that waits for
// this one. It tells whatever locks the caller holds then, so the holder of a
// state lock a listener's read takes releases that before Unlock. A second
// Unlock, and every other use after it, panics.
func (st *Storing) Unlock() {
	if st.ended {
		panic("changetx: the hold has ended")
	}
	st.ended = true
	if st.owned {
		st.lock.Unlock()
	}
	st.to.queue.Deliver(false)
}

// check fails a use of the hold after its end, and under the race detector one
// after its lock was released.
func (st *Storing) check() {
	if st.ended {
		panic("changetx: the hold has ended")
	}
	assertHeld(st.lock)
}
