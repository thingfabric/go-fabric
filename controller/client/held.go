// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/datatype"
)

// What the registry knows of each node it holds, and who may work on it.
//
// The registry has one lock, mu, and holds it for its table alone: never
// while a store writes, a node stops, a peer is deleted or an observer
// runs. What must not run twice at a time is entered in the table instead,
// with a channel that is closed when it ended, and whoever has to wait for
// it does so within its context:
//
//   - a node has one fabric operation (held.op);
//   - one removal the registry decides itself works on a node (held.removal):
//     Erase, the cull, the peer's leave. The cull passes a node with an
//     operation over and a leave one under decommission; otherwise a
//     removal runs beside the operation, which finds its node closed, and
//     Erase and Forget beside the others';
//   - one node is created per device and per address (creation), and none
//     for an address whose protocol peer is being deleted.

// operationKind is what a fabric operation does — matter.js FabricOperation
// (packages/node/src/node/client/Peers.ts:80 at effbe2151).
type operationKind uint8

const (
	opCommission operationKind = iota
	opDecommission
	opCertificateUpdate
	opKeepCommissioned
)

// String names the operation in the refusal of a second one.
func (k operationKind) String() string {
	return [...]string{"commission", "decommission", "certificate update", "take-back"}[k]
}

// verb is what the refused operation was to do to the node — matter.js
// FABRIC_OPERATION_VERBS (Peers.ts:82-86 at effbe2151).
func (k operationKind) verb() string {
	return [...]string{"commission", "decommission", "update the operational certificate of", "keep the commissioning of"}[k]
}

// operation is a fabric operation in flight — an entry of
// Peers.#fabricOperations (Peers.ts:104).
type operation struct {
	kind operationKind
	// left: the operation is a decommission whose device is off the
	// fabric. The node is no longer handed out for its device.
	left bool
	done chan struct{}
}

// removal is a delete in flight that no fabric operation runs.
type removal struct {
	// decided: the node goes. Until it is set the cull is still looking
	// at the node, and may leave it.
	decided bool
	done    chan struct{}
}

// held is one node of the registry; the registry's mu guards it.
type held struct {
	node    *Node
	op      *operation
	removal *removal
	// leave is the watch of the decommission in flight for the peer's
	// leave event.
	leave *leaveLatch
	// unfollow ends the record's following of the node's peer.
	unfollow func()
	// addr is the address [Registry.ForAddress] created the node for.
	addr *PeerAddress
	// deleting counts the deletes of the node under way; dropped: the
	// registry holds the node no longer.
	deleting int
	dropped  bool
}

// leaveLatch is the decommission's watch for the peer's leave event
// (CommissioningClient.ts:426-437 at effbe2151).
type leaveLatch struct {
	fabricIndex datatype.FabricIndex
	seen        atomic.Bool
}

// creation is a node being built for a device or an address.
type creation struct {
	id     string
	device string
	addr   *PeerAddress
	done   chan struct{}
}

// heldLocked is n's entry, nil when the registry does not hold n. The
// caller holds mu.
func (r *Registry) heldLocked(n *Node) *held {
	for _, h := range r.held {
		if h.node == n {
			return h
		}
	}
	return nil
}

// entries are the registry's nodes in the order they joined.
func (r *Registry) entries() []*held {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.held)
}

// until waits for done within ctx.
func until(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// activity counts what is under way. The registry's mu guards it.
type activity struct {
	n int
	// idle is closed when n reaches zero, nil while nobody waits.
	idle chan struct{}
}

func (a *activity) endLocked() {
	a.n--
	if a.n == 0 && a.idle != nil {
		close(a.idle)
		a.idle = nil
	}
}

// wait waits within ctx until nothing is under way.
func (a *activity) wait(ctx context.Context, mu *sync.Mutex) error {
	mu.Lock()
	if a.n == 0 {
		mu.Unlock()
		return nil
	}
	if a.idle == nil {
		a.idle = make(chan struct{})
	}
	idle := a.idle
	mu.Unlock()
	return until(ctx, idle)
}

// beginWorkLocked counts work; false once the registry is closed. The
// caller holds mu.
func (r *Registry) beginWorkLocked() bool {
	if r.closed {
		return false
	}
	r.work.n++
	return true
}

// runFabricOperation runs fn as the node's one fabric operation. Mirrors
// matter.js packages/node/src/node/client/Peers.ts:638-656 at effbe2151
// (Peers.#runFabricOperation): registered first, refused for a node that is
// gone (:641) or has one running (:642-647); the entry is removed and its
// waiters released however fn ends (:652-655). The context fn runs under
// ends with the registry too; an error that brings is [ErrClosed] as well.
func (r *Registry) runFabricOperation(ctx context.Context, n *Node, kind operationKind, fn func(ctx context.Context, h *held) error) error {
	h, op, err := r.registerOperation(ctx, n, kind)
	if err != nil {
		return err
	}
	defer r.endOperation(h, op)
	opCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(r.ctx, cancel)() //nolint:contextcheck // the registry's end, beside the caller's
	err = fn(opCtx, h)
	if err != nil && r.ctx.Err() != nil && ctx.Err() == nil && !errors.Is(err, ErrClosed) {
		return fmt.Errorf("%w: %w", ErrClosed, err)
	}
	return err
}

// registerOperation enters an operation of kind on n. It waits within ctx
// while the cull looks at the node; a node on its way out is [ErrClosed].
func (r *Registry) registerOperation(ctx context.Context, n *Node, kind operationKind) (*held, *operation, error) {
	for {
		closing, loadErr := n.isClosing(), n.LoadError()
		r.mu.Lock()
		h := r.heldLocked(n)
		switch {
		case r.closed || closing || h == nil || h.removal != nil && h.removal.decided:
			r.mu.Unlock()
			return nil, nil, ErrClosed
		case loadErr != nil:
			// A node that failed to load is refused with its load error before
			// anything runs, so no operation erases its stored data as a side
			// effect of failing; Forget is the explicit way to drop it. Mirrors
			// matter.js Peers.ts:641 at effbe2151 (assertNotGone, one gate for every
			// fabric operation, :607-632), which throws CrashedDependencyError with
			// the construction error as its cause for a crashed node
			// (packages/node/src/endpoint/properties/EndpointLifecycle.ts:146-175).
			r.mu.Unlock()
			return nil, nil, loadErr
		case h.op != nil:
			running := h.op.kind
			r.mu.Unlock()
			return nil, nil, inProgress(kind, n, running)
		case h.removal != nil:
			looking := h.removal.done
			r.mu.Unlock()
			if err := until(ctx, looking); err != nil {
				return nil, nil, err
			}
			continue
		}
		op := &operation{kind: kind, done: make(chan struct{})}
		h.op = op
		r.operations.n++
		r.mu.Unlock()
		return h, op, nil
	}
}

func (r *Registry) endOperation(h *held, op *operation) {
	r.mu.Lock()
	h.op = nil
	r.operations.endLocked()
	r.mu.Unlock()
	close(op.done)
}

// claim enters a decided removal of h's node, after the cull's look at it
// ended, which it waits for within ctx. A node that is gone, or that
// another removal takes, is [ErrClosed].
func (r *Registry) claim(ctx context.Context, h *held) (release func(), err error) {
	for {
		r.mu.Lock()
		switch {
		case h.dropped, h.removal != nil && h.removal.decided:
			r.mu.Unlock()
			return nil, ErrClosed
		case h.removal == nil:
			release = r.claimLocked(h, true)
			r.mu.Unlock()
			return release, nil
		}
		looking := h.removal.done
		r.mu.Unlock()
		if err := until(ctx, looking); err != nil {
			return nil, err
		}
	}
}

// claimIdle enters an undecided removal of h's node for the cull; nil when
// something works on the node, it is gone, or the registry is closed.
func (r *Registry) claimIdle(h *held) (release func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || h.dropped || h.op != nil || h.removal != nil {
		return nil
	}
	return r.claimLocked(h, false)
}

func (r *Registry) claimLocked(h *held, decided bool) (release func()) {
	own := &removal{decided: decided, done: make(chan struct{})}
	h.removal = own
	counted := r.beginWorkLocked()
	return func() {
		r.mu.Lock()
		h.removal = nil
		if counted {
			r.work.endLocked()
		}
		r.mu.Unlock()
		close(own.done)
	}
}

// decide makes h's removal final.
func (r *Registry) decide(h *held) {
	r.mu.Lock()
	h.removal.decided = true
	r.mu.Unlock()
}

// departing tells whether n is on its way out — it is handed out no more —
// and otherwise what, if anything, has to end before that is known: a
// decommission, or the cull's look at the node.
func (r *Registry) departing(n *Node) (gone bool, undecided <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.heldLocked(n)
	switch {
	case h == nil:
		return true, nil
	case h.removal != nil && h.removal.decided, h.op != nil && h.op.left:
		return true, nil
	case h.removal != nil:
		return false, h.removal.done
	case h.op != nil && h.op.kind == opDecommission:
		return false, h.op.done
	}
	return false, nil
}

// reserve answers with the node find finds, or, when there is none,
// reserves the creation of c: until release is called no second node is
// created for its device or address, and Close waits for it. find also
// answers with what it has to wait for before it can tell. c.id is the id
// the node takes, allocated when it is empty; an id a node holds is
// [ErrConfig].
func (r *Registry) reserve(ctx context.Context, c *creation, find func() (n *Node, undecided <-chan struct{})) (n *Node, release func(), err error) {
	for {
		r.mu.Lock()
		joined := r.joined
		r.mu.Unlock()
		n, undecided := find()
		if n != nil {
			return n, nil, nil
		}
		if undecided == nil {
			r.mu.Lock()
			switch {
			case r.closed:
				r.mu.Unlock()
				return nil, nil, ErrClosed
			case r.joined != joined:
				// A node joined after find looked.
				r.mu.Unlock()
				continue
			}
			if undecided = r.conflictLocked(c); undecided == nil {
				release, err = r.reserveLocked(c)
				r.mu.Unlock()
				return nil, release, err
			}
			r.mu.Unlock()
		}
		if err := until(ctx, undecided); err != nil {
			return nil, nil, err
		}
	}
}

// conflictLocked is the end of what stands in the way of c: a creation for
// the same device or address, or the delete of the address's protocol peer.
// The caller holds mu.
func (r *Registry) conflictLocked(c *creation) <-chan struct{} {
	for _, other := range r.creating {
		if c.device != "" && other.device == c.device || c.addr != nil && other.addr != nil && *other.addr == *c.addr {
			return other.done
		}
	}
	if c.addr != nil {
		if gone := r.peersGoing[*c.addr]; gone != nil {
			return gone
		}
	}
	return nil
}

func (r *Registry) reserveLocked(c *creation) (release func(), err error) {
	switch {
	case c.id == "":
		c.id = r.allocateIDLocked()
	case r.idTakenLocked(c.id):
		return nil, fmt.Errorf("%w: id %q is taken", ErrConfig, c.id)
	default:
		// A caller-chosen id is reserved as a stored one is, so the
		// counter never hands it to a second node (review II,
		// R2-P1-ctl-01; ahead of matter.js, whose Peers.ts:976 takes
		// options.id and whose ClientNodeStores.ts:77-81 allocateId
		// reserves no preassigned id, at effbe2151; by_design
		// BD-Matter-ReservedLocalIDs).
		r.reserveID(c.id)
	}
	c.done = make(chan struct{})
	r.creating = append(r.creating, c)
	r.beginWorkLocked()
	return func() {
		r.mu.Lock()
		r.creating = slices.DeleteFunc(r.creating, func(x *creation) bool { return x == c })
		r.work.endLocked()
		r.mu.Unlock()
		close(c.done)
	}, nil
}

// idTakenLocked reports an id a node holds or is being created with. The
// caller holds mu.
func (r *Registry) idTakenLocked(id string) bool {
	return slices.ContainsFunc(r.held, func(h *held) bool { return h.node.ID() == id }) ||
		slices.ContainsFunc(r.creating, func(c *creation) bool { return c.id == id })
}

// leavingRegistry reports h's node being deleted, or gone.
func (r *Registry) leavingRegistry(h *held) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return h.dropped || h.deleting > 0
}

// addressOf is n's peer address, nil when it has none.
func addressOf(n *Node) *PeerAddress {
	if a, ok := n.PeerAddress(); ok {
		return &a
	}
	return nil
}

// noteLeave is the latch's listener: a leave of the fabric index being
// removed, while the subscription is active, confirms the removal
// (:430-436, the guard :433). matter.js's listener runs inside the
// report's awaited emit, so a Leave of the priming report finds the
// subscription inactive; live — whether it was active when the report
// arrived — gives the Go listener the same answer (onLeave).
func (r *Registry) noteLeave(n *Node, fabricIndex datatype.FabricIndex, live bool) {
	var l *leaveLatch
	r.mu.Lock()
	if h := r.heldLocked(n); h != nil {
		l = h.leave
	}
	r.mu.Unlock()
	if l != nil && l.fabricIndex == fabricIndex && live && n.SubscriptionActive() {
		l.seen.Store(true)
	}
}

// watchLeave arms the latch for a leave of fabricIndex until stop.
func (r *Registry) watchLeave(h *held, fabricIndex datatype.FabricIndex) (latch *leaveLatch, stop func()) {
	latch = &leaveLatch{fabricIndex: fabricIndex}
	set := func(l *leaveLatch) {
		r.mu.Lock()
		h.leave = l
		r.mu.Unlock()
	}
	set(latch)
	return latch, func() { set(nil) }
}

// eraseNode is Erase for one node. A node another removal is taking is
// deleted beside it, as beside a fabric operation: that removal may be the
// one whose observer called Erase.
func (r *Registry) eraseNode(ctx context.Context, h *held) {
	n := h.node
	release, err := r.claim(ctx, h)
	if errors.Is(err, ErrClosed) {
		r.mu.Lock()
		gone := h.dropped
		r.mu.Unlock()
		if gone {
			return
		}
		err = nil
	}
	var dropped bool
	if err == nil {
		dropped, err = r.deleteNode(ctx, n, nil)
	}
	if err != nil {
		r.log.WarnContext(ctx, "matter.controller.client.registry.delete_failed", slog.String("node", n.ID()), slog.Any("err", err))
		if err := n.Close(ctx); err != nil {
			r.log.WarnContext(ctx, "matter.controller.client.registry.close_failed", slog.String("node", n.ID()), slog.Any("err", err))
		}
		dropped = r.drop(n)
	}
	if release != nil {
		release()
	}
	if dropped {
		tellDeleted(ctx, n)
	}
}
