// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"sync"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// serial runs a command handler under op: a server's commands, and the
// timer expiries and fabric removals that act through its port, run one
// at a time from their checks through the port call to their commit — as
// chip's handlers do on its single-threaded stack — so no two of them
// pass a bound or a state check that only one of them may. The host's
// methods never take op: a port may call them while a command waits on
// it. The command's changes are told once op is released ([holdOp]).
func serial(op sync.Locker, fn specserver.CommandHandler) specserver.CommandHandler {
	return func(ctx context.Context, fields any) (any, error) {
		ctx, tell := holdOp(ctx)
		defer tell()
		op.Lock()
		defer op.Unlock()
		return fn(ctx, fields)
	}
}

// afterOp collects the telling of every change made while a holder of op
// holds it — the [specserver.Tx] of its own changes, and what another
// server changed for it ([hostcall.TellLater]) — run once op is released (reentry): a
// change listener may call the server back — a host setter, which takes
// pub, or a command, which takes op — on the goroutine that tells it
// (specserver.AroundStore's rule, server.go). Each change stores under
// pub as it is made, so the stores keep op's and pub's order; only the
// telling waits, and a [contract.Change] names attributes, not values.
//
// commit closes it: a ctx carrying it that outlives the holder — kept past
// its tell — has no holder left to commit, so a change made under it is
// told at once, as outside a holder (begin).
type afterOp struct {
	mu   sync.Mutex
	tell []func()
	done bool
}

// afterOpKey carries a holder of op's [afterOp] in its ctx.
type afterOpKey struct{}

// ModuleRequestKey marks afterOpKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it, so a
// host setter a port calls with the command's ctx tells its own change.
func (afterOpKey) ModuleRequestKey() {}

// holdOp returns ctx carrying an [afterOp] for a holder of op to make its
// changes under, and tell, which commits them; the holder defers tell
// before it takes op, so it runs after op is released. A [Requestor]'s
// removal under deliver holds deliver as op.
func holdOp(ctx context.Context) (held context.Context, tell func()) {
	a := &afterOp{}
	return context.WithValue(ctx, afterOpKey{}, a), a.commit
}

func (a *afterOp) commit() {
	a.mu.Lock()
	tells := a.tell
	a.tell, a.done = nil, true
	a.mu.Unlock()
	for _, tell := range tells {
		tell()
	}
}

// add keeps tell for commit, false once commit ran.
func (a *afterOp) add(tell func()) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.done {
		a.tell = append(a.tell, tell)
	}
	return !a.done
}

// tellAfterOp is ctx for a call of another server under op: that server's
// observers hear of its change with this one's, once op is released.
func tellAfterOp(ctx context.Context) context.Context {
	a, ok := ctx.Value(afterOpKey{}).(*afterOp)
	if !ok {
		return ctx
	}
	return hostcall.TellLater(ctx, func(tell func()) {
		if !a.add(tell) {
			tell()
		}
	})
}

// begin opens a change's [specserver.Tx] on srv under ctx, and tell, which
// the change defers before it takes pub: inside a holder of op ([holdOp])
// the Tx joins the holder's and tell does nothing, so it is told after op
// is released; outside one — or under a holder that told already — tell
// commits it, after pub is released.
func begin(ctx context.Context, srv *specserver.Server) (tx *specserver.Tx, tell func()) {
	tx = srv.Begin(ctx)
	return tx, afterRelease(ctx, tx.Commit)
}

// afterRelease is fn for the caller to defer before it takes pub. Inside a
// holder of op fn joins what the holder tells, in order, and the function
// returned does nothing.
func afterRelease(ctx context.Context, fn func()) func() {
	if a, ok := ctx.Value(afterOpKey{}).(*afterOp); ok && a.add(fn) {
		return func() {}
	}
	return fn
}

// kept is the state a server keeps beside the attributes that publish it,
// and the one way it changes: an edit of a copy that is published and kept
// together, or neither. mu guards state; pub, taken before it, holds one
// change at a time from the copy to the store, so changes land in order.
type kept[S any] struct {
	pub, mu *sync.Mutex
	state   *S
	// clone is a copy an edit may write to: deep where the state is.
	clone func(S) S
	// then, when not nil, runs under mu once the state is the new one.
	then func()
}

// change runs edit on a copy of the state. The values edit returns are
// published on srv under ctx as origin's, and in the store's own hold the copy
// becomes the state, so nobody reads one without the other. A nil map changes
// nothing, an empty one the state alone; values the store refuses change nothing and are the
// error. The change is told after pub's release, or op's ([begin]).
func (k kept[S]) change(ctx context.Context, srv *specserver.Server, origin contract.Origin, edit func(next *S) map[datatype.AttributeID]any) error {
	tx, tell := begin(ctx, srv)
	defer tell()
	k.pub.Lock()
	defer k.pub.Unlock()
	return k.store(tx, origin, edit)
}

// store is [kept.change] in tx, for a caller that holds pub.
func (k kept[S]) store(tx *specserver.Tx, origin contract.Origin, edit func(next *S) map[datatype.AttributeID]any) error {
	k.mu.Lock()
	next := k.clone(*k.state)
	k.mu.Unlock()
	values := edit(&next)
	if values == nil {
		return nil
	}
	keep := func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		*k.state = next
		if k.then != nil {
			k.then()
		}
	}
	if len(values) == 0 {
		keep()
		return nil
	}
	return tx.SetAttributesKept(origin, specbase.Values(values), keep)
}

// published keeps of values those named by ids that inst serves; nil without
// an id.
func published(inst *specserver.Elements, values map[datatype.AttributeID]any, ids []datatype.AttributeID) map[datatype.AttributeID]any {
	if len(ids) == 0 {
		return nil
	}
	out := make(map[datatype.AttributeID]any, len(ids))
	for _, id := range ids {
		if v, ok := values[id]; ok && inst.Serves(id) {
			out[id] = v
		}
	}
	return out
}

// opLock is a command serialisation that a caller may also take with a
// context ([opLock.LockContext]): a wait that the caller's end must end —
// a node's peer-gone keeper, which Stop waits for — gives up when the
// context ends instead of outliving it behind a port call that does not
// return. Lock and Unlock are a mutex's; the zero value is unlocked.
type opLock struct {
	once sync.Once
	slot chan struct{}
}

func (l *opLock) ch() chan struct{} {
	l.once.Do(func() { l.slot = make(chan struct{}, 1) })
	return l.slot
}

// Lock takes the serialisation, waiting as long as it is held.
func (l *opLock) Lock() { l.ch() <- struct{}{} }

// Unlock releases it; releasing one not held panics, as a mutex's does.
func (l *opLock) Unlock() {
	select {
	case <-l.ch():
	default:
		panic("camera: unlock of an unlocked opLock")
	}
}

// LockContext takes the serialisation unless ctx ends first; an ended
// ctx takes nothing, also when the serialisation is free.
func (l *opLock) LockContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case l.ch() <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
