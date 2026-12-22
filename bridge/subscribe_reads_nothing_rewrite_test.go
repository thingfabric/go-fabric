// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// rewritingRows is a stored ACL whose every rewrite gives the rows new
// ids and positions, as a store's ReplaceACL does (DELETE + INSERT, the id
// AUTOINCREMENT).
type rewritingRows struct {
	mu     sync.Mutex
	rows   []store.ACLEntry
	nextID int64
}

func (r *rewritingRows) rewrite(entries ...store.ACLEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = nil
	for i, e := range entries {
		r.nextID++
		e.ID, e.Position = r.nextID, uint16(i) //nolint:gosec // a handful of test rows
		r.rows = append(r.rows, e)
	}
}

func (r *rewritingRows) ListACL(_ context.Context, fabricIndex datatype.FabricIndex) ([]store.ACLEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.ACLEntry
	for _, e := range r.rows {
		if e.FabricIndex == fabricIndex {
			out = append(out, e)
		}
	}
	return out, nil
}

// TestSubjectReadsNothingTreatsAnEqualRewriteAsOneACL (#713, Fable low
// on subjectAccess): the refusing observations compare the entries'
// content, not the rows' ids. A rewrite of the fabric's ACL with the same
// content between two refusing observations is the same ACL, so the
// second observation ends the subscription; a rewrite that changes the
// content still starts the count again.
func TestSubjectReadsNothingTreatsAnEqualRewriteAsOneACL(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		other := func(subject uint64) store.ACLEntry {
			return store.ACLEntry{FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{subject}}
		}
		rows := &rewritingRows{}
		rows.rewrite(other(0xA0AD))
		b := newStartedBridge(t)
		mustAttachRoot(t, b, []contract.ClusterServer{&countingOnOff{}})
		b.AttachACLLister(core.StoredACL{Store: rows})
		if err := b.Reassemble(t.Context()); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		target, sub := readsNothingSubscription(rootOnOffPath())
		ctx := t.Context()

		if b.subjectReadsNothing(ctx, b.Dispatcher(), target, sub) {
			t.Fatal("the subject reads nothing after one observation of the ACL, want a second one first")
		}
		rows.rewrite(other(0xA0AE)) // changed content, still refusing
		if b.subjectReadsNothing(ctx, b.Dispatcher(), target, sub) {
			t.Fatal("the subject reads nothing at an observation of an ACL whose content changed, want the count started again")
		}
		rows.rewrite(other(0xA0AE)) // the same content, new row ids
		if !b.subjectReadsNothing(ctx, b.Dispatcher(), target, sub) {
			t.Fatal("a rewrite with the same content counted as another ACL: the subject refused at two observations is not found to read nothing")
		}
	})
}
