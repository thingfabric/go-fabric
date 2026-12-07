// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"bytes"
	"context"
	"reflect"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// ensureRig is an AccessControl over a memstore holding one committed and
// one AddNOC-pending fabric, with an event recorder.
type ensureRig struct {
	a                  *AccessControl
	st                 *memstore.Store
	committed, pending datatype.FabricIndex
	events             *eventCount
}

type eventCount struct {
	mu sync.Mutex
	n  int
}

func (e *eventCount) MatterEmitEvent(datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	e.mu.Lock()
	e.n++
	e.mu.Unlock()
}

func (e *eventCount) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.n
}

func newEnsureRig(t *testing.T) ensureRig {
	t.Helper()
	ctx := context.Background()
	st := memstore.New()
	add := func(id uint64, pending store.FabricPending) datatype.FabricIndex {
		idx, err := st.AddFabric(ctx, store.FabricRecord{
			FabricID: datatype.FabricID(id), NodeID: 2, Pending: pending,
			RootPublicKey: append([]byte{0x04}, bytes.Repeat([]byte{byte(id)}, 64)...),
		})
		if err != nil {
			t.Fatal(err)
		}
		return idx
	}
	r := ensureRig{st: st, committed: add(1, store.FabricCommitted), pending: add(2, store.FabricPendingAdd), events: &eventCount{}}
	admin := store.ACLEntry{FabricIndex: r.committed, Privilege: store.PrivilegeAdminister, AuthMode: store.AuthModeCASE, Subjects: []uint64{0x1001}}
	if err := st.ReplaceACL(ctx, r.committed, []store.ACLEntry{admin}); err != nil {
		t.Fatal(err)
	}
	a, err := NewAccessControl(ctx, AccessControlConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	a.SetMatterEventEmitter(r.events)
	r.a = a
	return r
}

func operateEntry(fabric datatype.FabricIndex, ep datatype.EndpointNumber, cl datatype.ClusterID) store.ACLEntry {
	return store.ACLEntry{
		FabricIndex: fabric, Privilege: store.PrivilegeOperate, AuthMode: store.AuthModeCASE,
		Targets: []store.ACLTarget{{Endpoint: &ep, Cluster: &cl}},
	}
}

// TestAccessControlEnsureEntry: EnsureEntry stores an entry the committed
// fabric's list lacks once — a second call stores nothing — moves the
// DataVersion only when it stored, and emits no AccessControlEntryChanged
// for the local entry (plan-pr-b §1.4). A fabric an AddNOC has not
// committed, a fabric the store does not list and an invalid fabric index
// get nothing.
func TestAccessControlEnsureEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newEnsureRig(t)
	entry := operateEntry(r.committed, 1, 0x0029)

	v0 := r.a.MatterDataVersion()
	if added, err := r.a.EnsureEntry(ctx, contractACLEntry(entry)); err != nil || !added {
		t.Fatalf("first EnsureEntry = %v, %v; want stored", added, err)
	}
	v1 := r.a.MatterDataVersion()
	if v1 == v0 {
		t.Error("the stored entry did not move the DataVersion")
	}
	if added, err := r.a.EnsureEntry(ctx, contractACLEntry(entry)); err != nil || added {
		t.Fatalf("second EnsureEntry = %v, %v; want nothing stored", added, err)
	}
	if r.a.MatterDataVersion() != v1 {
		t.Error("an entry already held moved the DataVersion")
	}
	acl, err := r.st.ListACL(ctx, r.committed)
	if err != nil || len(acl) != 2 {
		t.Fatalf("ACL after two EnsureEntry = %v, %v; want the admin entry and one Operate entry", acl, err)
	}
	if n := r.events.count(); n != 0 {
		t.Errorf("EnsureEntry emitted %d events, want none", n)
	}

	for _, c := range []struct {
		name   string
		fabric datatype.FabricIndex
		err    bool
	}{
		{"pending fabric", r.pending, false},
		{"unlisted fabric", 9, false},
		{"invalid fabric index", 0, true},
	} {
		added, err := r.a.EnsureEntry(ctx, contractACLEntry(operateEntry(c.fabric, 1, 0x0029)))
		if added || (err != nil) != c.err {
			t.Errorf("%s: EnsureEntry = %v, %v; want nothing stored, error %t", c.name, added, err, c.err)
		}
	}
	if acl, err := r.st.ListACL(ctx, r.pending); err != nil || len(acl) != 0 {
		t.Errorf("the pending fabric's ACL %v, %v; want it untouched", acl, err)
	}
}

// TestAccessControlEnsureEntryUnderAControllerWrite: EnsureEntry and a
// controller's write of the same fabric's Acl are each one step under the
// write lock, so the outcome is one of the two serial orders — the write
// first, then the entry appended to it; or the entry first, then the
// write's list replacing it. The interleaving that loses the controller's
// entry (both read the admin-only list, the write stores, the append
// stores over it) never shows. Run under -race (make race).
func TestAccessControlEnsureEntryUnderAControllerWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for range 50 {
		r := newEnsureRig(t)
		admin := AccessControlEntryStruct{Privilege: 5, AuthMode: 2, Subjects: []uint64{0x1001}, FabricIndex: r.committed}
		ctrl := AccessControlEntryStruct{Privilege: 3, AuthMode: 2, Subjects: []uint64{0x2002}, FabricIndex: r.committed}
		node := operateEntry(r.committed, 1, 0x0029)
		var wg sync.WaitGroup
		var werr, eerr error
		wg.Go(func() {
			_, werr = r.a.MatterWrite(contract.WithSubject(ctx, contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: r.committed, FabricFiltered: true}), accessControlAttrACL, []AccessControlEntryStruct{admin, ctrl})
		})
		wg.Go(func() { _, eerr = r.a.EnsureEntry(ctx, contractACLEntry(node)) })
		wg.Wait()
		if werr != nil || eerr != nil {
			t.Fatalf("write %v, EnsureEntry %v", werr, eerr)
		}
		acl, err := r.st.ListACL(ctx, r.committed)
		if err != nil {
			t.Fatal(err)
		}
		got := make([]AccessControlEntryStruct, 0, len(acl))
		for _, e := range acl {
			s := aclEntryStruct(e)
			got = append(got, s)
		}
		writeFirst := []AccessControlEntryStruct{admin, ctrl, aclEntryStruct(node)}
		ensureFirst := []AccessControlEntryStruct{admin, ctrl}
		if !reflect.DeepEqual(got, writeFirst) && !reflect.DeepEqual(got, ensureFirst) {
			t.Fatalf("ACL after a concurrent write and EnsureEntry = %+v; want one of the serial orders", got)
		}
	}
}
