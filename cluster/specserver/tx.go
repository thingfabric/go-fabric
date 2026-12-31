// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// Tx is one host set on a [Server]: the changes its [Tx.SetAttributes],
// [Tx.MarkChanged] and [Tx.MarkQuietChanged] make are stored at once and
// told when [Tx.Commit] closes it — the data version advanced once,
// before any listener is told, then, in the order of the stores, one
// [contract.Change] for what one origin stored in a row, to the change
// listeners and then to the report listeners. A
// server built on a Server applies a host set that touches several
// attributes, or several setters, through one Tx, so the set is one
// change and one data-version advance, whichever package the server
// lives in.
//
// The Tx collects only what is made through it. A change the server makes
// meanwhile from anywhere else — a command, a timer, a controller's write,
// another goroutine's Set — is stored at once, is its own change, and is told in
// the place of its store: behind what the Tx stored before it, so not before the
// Tx is committed. What the Tx stores after such a change is then a further
// change of the Tx. A change
// made through the Tx while a controller write's commit is open on the
// server joins that commit instead, as a [Server.SetAttributesFrom] there
// does: the write advances the version and tells it once it left its
// window, not the Tx. A caller that keeps its own copy of a stored
// attribute therefore keeps it in [Tx.SetAttributesKept]'s keep, not
// between the Tx's Set and its Commit: only keep is ordered before every
// listener, the write's included.
//
// A Tx is used by the call that began it, and committed once; after
// [Tx.Commit] every change made through it is told as one made without it.
type Tx struct {
	s   *Server
	ctx context.Context
	tx  *changetx.Tx
}

// Begin opens a host set on s: a [Tx] that collects the changes made
// through it until [Tx.Commit]. ctx is the set's — the host's, or the
// command's that stores its result — entered as [Server.Set] enters it:
// every Set and mark made through the Tx runs under it, and its listeners
// are told under it.
func (s *Server) Begin(ctx context.Context) *Tx {
	ctx = hostcall.Enter(ctx)
	return &Tx{s: s, ctx: ctx, tx: changetx.Begin(ctx, &s.changes)}
}

// SetAttributes is [Server.SetAttributesFrom] with the attributes patch
// sets ([Patch.AttributeValues]), as a part of t's host set: every value
// is judged against the state the patch makes and stored now, or none is;
// the change is told, and the data version advanced, when t commits.
func (t *Tx) SetAttributes(origin contract.Origin, patch Patch) error {
	return t.s.setAttributesKept(t.ctx, t.tx, origin, patch.AttributeValues(), nil)
}

// SetAttributesKept is [Tx.SetAttributes] with keep, as
// [Server.SetAttributesKept] takes it: keep runs under the Server's lock
// once the values are stored and before any listener is told — the Tx's
// at Commit, or an open controller write's commit the Set joined — and a
// refused Set runs it not at all. keep must not call the Server or t, nor
// block.
func (t *Tx) SetAttributesKept(origin contract.Origin, patch Patch, keep func()) error {
	return t.s.setAttributesKept(t.ctx, t.tx, origin, patch.AttributeValues(), keep)
}

// MarkChanged is [Server.MarkChanged] as a part of t's host set: the change
// is told, and the data version advanced, when t commits.
func (t *Tx) MarkChanged(attrIDs ...datatype.AttributeID) error {
	return t.s.markChanged(t.ctx, t.tx, attrIDs...)
}

// MarkQuietChanged is [Server.MarkQuietChanged] as a part of t's host
// set: the change listeners learn of the change when t commits, and the
// attribute's throttle runs after them.
func (t *Tx) MarkQuietChanged(attrID datatype.AttributeID) error {
	return t.s.markQuietChanged(t.ctx, t.tx, attrID)
}

// Commit closes t and tells what it collected, once: the data version
// advances once for the set — before any listener is told — and the
// listeners learn of every change the set made. A set that changed
// nothing advances and tells nothing; a second Commit does nothing.
func (t *Tx) Commit() { t.tx.Close() }
