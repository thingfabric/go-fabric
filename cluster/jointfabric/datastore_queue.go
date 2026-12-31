// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jointfabric

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
)

// A node takes one sync at a time, in the order the changes were made. An
// ACL or binding entry reaches the node as a read of its whole list and a
// write back, so two of them at once would lose one; a group and its key
// set, or one entry's add and its removal, must arrive in order. A
// refresh holds the node until it ends. Different nodes do not wait for
// each other.
//
// A change collects its syncs in a [syncPlan]. Once the change is saved,
// still under the datastore's lock, the plan takes one [turn] per node; the
// host's method or the command's goroutine then runs the turns.
//
// The rules are connectedhomeip's RunOrQueueNodeSync, FinishNodeSync,
// HasNodeSyncCapacity and StartEntrySync (JointFabricDatastore.cpp:2855-2906,
// :2977-3029 at 043d5633). There each completion starts the next queued
// operation; here a sync is a function that returns when the node answered.

// MaxQueuedNodeSyncs is how many syncs may wait for one node beside the one
// it is taking. An operation that would queue more answers BUSY and changes
// nothing (kMaxQueuedNodeSyncs, JointFabricDatastore.h:303 at 043d5633).
const MaxQueuedNodeSyncs = 64

// nodeSync brings one entry to its node and settles it in the tables.
type nodeSync func(ctx context.Context) error

// syncPlan is what a change still has to send, by node.
type syncPlan struct {
	nodes []datatype.NodeID
	syncs map[datatype.NodeID][]nodeSync
}

func (p *syncPlan) add(node datatype.NodeID, s nodeSync) {
	if p.syncs == nil {
		p.syncs = map[datatype.NodeID][]nodeSync{}
	}
	if _, ok := p.syncs[node]; !ok {
		p.nodes = append(p.nodes, node)
	}
	p.syncs[node] = append(p.syncs[node], s)
}

// nodeQueue is the turns waiting for a node; the first one has it.
type nodeQueue struct{ turns []*turn }

// turn is one operation's syncs to one node, run while it has the node.
type turn struct {
	node  datatype.NodeID
	queue *nodeQueue
	// ready is closed once the turn has the node.
	ready chan struct{}
	syncs []nodeSync
	// waiting is how many of syncs have not started.
	waiting int
}

func (t *turn) grant() {
	if t.waiting > 0 {
		t.waiting-- // the first sync starts with the turn
	}
	close(t.ready)
}

// waitingLocked is how many syncs wait for the node.
func (d *Datastore) waitingLocked(node datatype.NodeID) int {
	n := 0
	if q := d.queues[node]; q != nil {
		for _, t := range q.turns {
			n += t.waiting
		}
	}
	return n
}

// roomLocked answers BUSY when n more syncs to the node would wait beyond
// the bound. An operation asks before it changes anything, so that the
// administrator's retry repeats the whole of it.
func (d *Datastore) roomLocked(node datatype.NodeID, n int) error {
	bound := MaxQueuedNodeSyncs
	if d.queues[node] == nil {
		bound++ // an idle node takes the first at once
	}
	if d.waitingLocked(node)+n > bound {
		return spec.Errorf(contract.StatusBusy, "JointFabricDatastore: node 0x%016X has %d syncs waiting", node, d.waitingLocked(node))
	}
	return nil
}

// roomForLocked is roomLocked for several nodes.
func (d *Datastore) roomForLocked(counts map[datatype.NodeID]int) error {
	for node, n := range counts {
		if err := d.roomLocked(node, n); err != nil {
			return err
		}
	}
	return nil
}

// takeTurnLocked puts the syncs at the end of the node's queue.
func (d *Datastore) takeTurnLocked(node datatype.NodeID, syncs []nodeSync) *turn {
	q := d.queues[node]
	if q == nil {
		q = &nodeQueue{}
		if d.queues == nil {
			d.queues = map[datatype.NodeID]*nodeQueue{}
		}
		d.queues[node] = q
	}
	t := &turn{node: node, queue: q, ready: make(chan struct{}), syncs: syncs, waiting: len(syncs)}
	q.turns = append(q.turns, t)
	if len(q.turns) == 1 {
		t.grant()
	}
	return t
}

func (d *Datastore) takeTurnsLocked(p *syncPlan) []*turn {
	turns := make([]*turn, len(p.nodes))
	for i, node := range p.nodes {
		turns[i] = d.takeTurnLocked(node, p.syncs[node])
	}
	return turns
}

// leave ends a turn, or gives up waiting for it, and passes the node on.
func (d *Datastore) leave(t *turn) {
	d.mu.Lock()
	defer d.mu.Unlock()
	q := t.queue
	i := slices.Index(q.turns, t)
	if i < 0 {
		return
	}
	q.turns = slices.Delete(q.turns, i, i+1)
	switch {
	case len(q.turns) == 0:
		if d.queues[t.node] == q { // a wipe starts the queues anew
			delete(d.queues, t.node)
		}
	case i == 0:
		q.turns[0].grant()
	}
}

// runTurn waits for the node and runs the turn's syncs. It ends early when
// ctx does: what was not sent stays Pending or DeletePending for the next
// refresh.
func (d *Datastore) runTurn(ctx context.Context, t *turn) error {
	defer d.leave(t)
	select {
	case <-t.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	var errs []error
	for i, s := range t.syncs {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if i > 0 {
			d.mu.Lock()
			t.waiting--
			d.mu.Unlock()
		}
		if err := contained("sync", func() error { return s(ctx) }); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// errPortPanicked is the error of a sync or a refresh in which the host's
// port panicked.
var errPortPanicked = errors.New("jointfabric: the host's DatastoreSync panicked")

// contained is fn, a panic of the host's port in it logged and returned as
// [errPortPanicked]: a command's syncs run on goroutines of the server's own,
// with nothing above that recovers. The entry stays Pending, and the node's
// next refresh sends it again.
func contained(what string, fn func() error) (err error) {
	if observe.Contain(nil, "matter.joint_fabric.panic", what, func() { err = fn() }) {
		return errPortPanicked
	}
	return err
}

// runTurns runs the turns of one operation, the nodes side by side; the
// errors are joined under ErrSync.
func (d *Datastore) runTurns(ctx context.Context, turns []*turn) error {
	errs := make([]error, len(turns))
	var wg sync.WaitGroup
	for i, t := range turns[min(1, len(turns)):] {
		wg.Go(func() { errs[i+1] = d.runTurn(ctx, t) })
	}
	if len(turns) > 0 {
		errs[0] = d.runTurn(ctx, turns[0])
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w: %w", ErrSync, err)
	}
	return nil
}

// syncFailure is the FailureCode of a sync that ended with err: the IM
// status the error names, TIMEOUT for a deadline, else FAILURE
// (detail::SyncFailureCode, JointFabricDatastore.h:136-147 at 043d5633).
func syncFailure(err error) contract.Status {
	if !specserver.CarriesStatus(err) && errors.Is(err, context.DeadlineExceeded) {
		return contract.StatusTimeout
	}
	return specserver.StatusOf(err)
}

// permanent reports a failure a retry would not cure: a refresh drops the
// entry instead of sending it again (IsUnrecoverableCommitFailure,
// JointFabricDatastore.cpp:51-61 at 043d5633).
func permanent(s dsdef.DatastoreStatusEntryStruct) bool {
	return s.State == stateCommitFailed && (s.FailureCode == contract.StatusConstraintError || s.FailureCode == contract.StatusResourceExhausted)
}

func markFailed[E any, P synced[E]](e P, code contract.Status) {
	e.status().State, e.status().FailureCode = stateCommitFailed, code
}

// entrySync says how one entry reaches its node.
type entrySync[E any, P synced[E]] struct {
	list *[]E
	attr datatype.AttributeID
	at   func(*E) bool
	// send returns the port call for the entry — its state is Pending or
	// DeletePending, whatever failed before — or nil when there is nothing
	// to send now. It runs under the lock.
	send func(e E) func(ctx context.Context) error
	// strict leaves a failure unrecorded when the entry took another value
	// while it was sent. A queued sync records it all the same: the node
	// has neither value, and a group waits on its key set's failure.
	strict bool
	// landed, when set, sees the entry once its node took what was sent,
	// also when the entry changed meanwhile.
	landed func(e P)
}

// syncOf is the sync of one entry. The entry is looked up when the sync
// starts: it sends what the entry is by then — its removal, or its value
// unless that is committed already. The answer to an add settles an add and
// the answer to a removal a removal: an entry that went from one to the
// other meanwhile is its next sync's.
func syncOf[E any, P synced[E]](d *Datastore, s entrySync[E, P]) nodeSync {
	return func(ctx context.Context) error {
		d.mu.Lock()
		if err := d.liveLocked(ctx); err != nil {
			d.mu.Unlock()
			return err
		}
		held := P(find(*s.list, s.at))
		if held == nil || (!removing(held) && held.status().State == stateCommitted) {
			d.mu.Unlock()
			return nil
		}
		sent := *held
		removal, rev := removing(held), held.state().rev
		P(&sent).status().State = statePending
		if removal {
			P(&sent).status().State = stateDeletePending
		}
		call := s.send(sent)
		d.mu.Unlock()
		if call == nil {
			return nil
		}
		err := call(ctx)
		if err != nil && ctx.Err() != nil {
			return err // given up, not refused: the entry stays as it is
		}
		return errors.Join(err, d.commit(ctx, func() {
			e := P(find(*s.list, s.at))
			if e == nil {
				return
			}
			if err == nil && s.landed != nil {
				s.landed(e)
			}
			if removing(e) != removal {
				return
			}
			switch {
			case err != nil:
				if s.strict && e.state().rev != rev {
					return
				}
				markFailed(e, syncFailure(err))
			case removal:
				drop(s.list, s.at)
			case e.state().rev == rev:
				e.status().State, e.status().FailureCode = stateCommitted, 0
			default:
				return
			}
			d.markLocked(s.attr)
		}))
	}
}

// keySetSync brings a node's key set entry to it.
func (d *Datastore) keySetSync(node datatype.NodeID, id uint16) nodeSync {
	return syncOf(d, entrySync[nodeKeySetEntry, *nodeKeySetEntry]{
		list: &d.t.NodeKeySets, attr: dsdef.AttrNodeKeySetList, at: keySetAt(node, id),
		send: func(e nodeKeySetEntry) func(context.Context) error {
			return func(ctx context.Context) error {
				return d.sync.SyncNodeKeySet(ctx, node, e.DatastoreNodeKeySetEntryStruct)
			}
		},
	})
}

// groupSync brings a membership to its node. With needs, an add is held
// back while the node's entry of that key set is CommitFailed: the node
// refuses a group whose key set it lacks for good, and the next refresh
// would drop the membership (StartEndpointGroupEntrySync,
// JointFabricDatastore.cpp:3039-3067 at 043d5633). It stays Pending.
func (d *Datastore) groupSync(node datatype.NodeID, endpoint datatype.EndpointNumber, group datatype.GroupID, needs *uint16) nodeSync {
	return d.groupSyncOf(node, endpoint, group, needs, false)
}

func (d *Datastore) groupSyncOf(node datatype.NodeID, endpoint datatype.EndpointNumber, group datatype.GroupID, needs *uint16, strict bool) nodeSync {
	return syncOf(d, entrySync[groupEntry, *groupEntry]{
		list: &d.t.EndpointGroupIDs, attr: dsdef.AttrEndpointGroupIdList, at: groupAt(node, endpoint, group), strict: strict,
		send: func(e groupEntry) func(context.Context) error {
			if needs != nil && !removing(&e) {
				if ks := find(d.t.NodeKeySets, keySetAt(node, *needs)); ks != nil && ks.StatusEntry.State == stateCommitFailed {
					return nil
				}
			}
			return func(ctx context.Context) error {
				return d.sync.SyncEndpointGroupID(ctx, node, e.DatastoreEndpointGroupIDEntryStruct)
			}
		},
	})
}

// bindingSync brings a binding to its node: the endpoint's list is read,
// the entry added or its target removed, and the list written when that
// changed it. The merge is the datastore's, so every host writes a list and
// the port has no write of one entry.
func (d *Datastore) bindingSync(node datatype.NodeID, endpoint datatype.EndpointNumber, listID uint16) nodeSync {
	return syncOf(d, entrySync[bindingEntry, *bindingEntry]{
		list: &d.t.Bindings, attr: dsdef.AttrEndpointBindingList, at: bindingAt(node, endpoint, listID),
		send: func(e bindingEntry) func(context.Context) error {
			entry := e.Clone()
			return func(ctx context.Context) error {
				current, err := d.sync.FetchEndpointBindingList(ctx, node, endpoint)
				if err != nil {
					return fmt.Errorf("FetchEndpointBindingList: %w", err)
				}
				list, changed := editBindings(current, entry)
				if !changed {
					return nil
				}
				if err := d.live(ctx); err != nil {
					return err
				}
				if err := d.sync.SyncEndpointBindings(ctx, node, endpoint, list); err != nil {
					return fmt.Errorf("SyncEndpointBindings: %w", err)
				}
				return nil
			}
		},
	})
}

// aclSync brings an ACL entry to its node, merged into the node's list as
// bindingSync merges a binding: a value an update superseded
// is replaced, and leaves with the entry when it is removed. Once the node
// has the value sent, that is what a later update supersedes
// (StartAclEntrySync, JointFabricDatastore.cpp:2908-2974 at 043d5633).
func (d *Datastore) aclSync(node datatype.NodeID, listID uint16) nodeSync {
	return func(ctx context.Context) error {
		var sent aclValue
		var removal bool
		return syncOf(d, entrySync[aclEntry, *aclEntry]{
			list: &d.t.ACLs, attr: dsdef.AttrNodeAclList, at: aclAt(node, listID),
			send: func(e aclEntry) func(context.Context) error {
				sent, removal = e.clone(), removing(&e)
				entry := e.encode()
				var superseded *aclValue
				if e.Superseded != nil {
					superseded = new(e.Superseded.clone())
				}
				return func(ctx context.Context) error { return d.editNodeACL(ctx, node, entry, superseded) }
			},
			landed: func(e *aclEntry) {
				if !removal {
					e.nodeHolds(sent)
				}
			},
		})(ctx)
	}
}

// nodeHolds records that the node has v: it is the entry's value, or the
// one the entry's own replaces.
func (e *aclEntry) nodeHolds(v aclValue) {
	e.Superseded = nil
	if !e.equal(v) {
		e.Superseded = &v
	}
}

// editNodeACL reads the node's ACL, edits the entry in and writes the list
// when that changed it.
func (d *Datastore) editNodeACL(ctx context.Context, node datatype.NodeID, entry dsdef.DatastoreACLEntryStruct, superseded *aclValue) error {
	current, err := d.sync.FetchACLList(ctx, node)
	if err != nil {
		return fmt.Errorf("FetchACLList: %w", err)
	}
	list, changed := editACL(current, entry, superseded)
	if !changed {
		return nil
	}
	if err := d.live(ctx); err != nil {
		return err
	}
	if err := d.sync.SyncACLs(ctx, node, list); err != nil {
		return fmt.Errorf("SyncACLs: %w", err)
	}
	return nil
}
