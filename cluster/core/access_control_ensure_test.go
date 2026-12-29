// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"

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

func (e *eventCount) MatterEmitEvent(context.Context, datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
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
	admin := store.ACLEntry{FabricIndex: r.committed, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{0x1001}}
	if err := st.ReplaceACL(ctx, r.committed, []store.ACLEntry{admin}); err != nil {
		t.Fatal(err)
	}
	a, err := NewAccessControl(ctx, AccessControlConfig{Version: versiontest.Profile(), Store: st})
	if err != nil {
		t.Fatal(err)
	}
	a.SetMatterEventEmitter(r.events)
	r.a = a
	return r
}

func operateEntry(fabric datatype.FabricIndex, ep datatype.EndpointNumber, cl datatype.ClusterID) store.ACLEntry {
	return store.ACLEntry{
		FabricIndex: fabric, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeCASE,
		Targets: []store.ACLTarget{{Endpoint: &ep, Cluster: &cl}},
	}
}

// TestAccessControlEnsureEntry: EnsureEntry stores an entry the committed
// fabric's list lacks once — a second call stores nothing — moves the
// DataVersion only when it stored, and emits no AccessControlEntryChanged
// for the local entry. A fabric an AddNOC has not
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
		admin := acldef.AccessControlEntryStruct{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{0x1001}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: r.committed}
		ctrl := acldef.AccessControlEntryStruct{Privilege: 3, AuthMode: 2, Subjects: spec.ValueOf([]uint64{0x2002}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: r.committed}
		node := operateEntry(r.committed, 1, 0x0029)
		var wg sync.WaitGroup
		var werr, eerr error
		wg.Go(func() {
			_, werr = r.a.MatterWrite(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: r.committed, FabricFiltered: true}), acldef.AttrAcl, []acldef.AccessControlEntryStruct{admin, ctrl})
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
		got := make([]acldef.AccessControlEntryStruct, 0, len(acl))
		for _, e := range acl {
			s := aclEntryStruct(e)
			got = append(got, s)
		}
		writeFirst := []acldef.AccessControlEntryStruct{admin, ctrl, aclEntryStruct(node)}
		ensureFirst := []acldef.AccessControlEntryStruct{admin, ctrl}
		if !reflect.DeepEqual(got, writeFirst) && !reflect.DeepEqual(got, ensureFirst) {
			t.Fatalf("ACL after a concurrent write and EnsureEntry = %+v; want one of the serial orders", got)
		}
	}
}

// TestAccessControlEnsureEntryRefusesAnInvalidEntry: EnsureEntry refuses
// what a controller's write of Acl refuses about one entry, before anything
// is read or stored: the list and the DataVersion stay as they were.
func TestAccessControlEnsureEntryRefusesAnInvalidEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newEnsureRig(t)
	valid := contractACLEntry(operateEntry(r.committed, 1, 0x0029))
	before, err := r.st.ListACL(ctx, r.committed)
	if err != nil {
		t.Fatal(err)
	}
	v0 := r.a.MatterDataVersion()
	group := func(e *contract.ACLEntry) { e.AuthMode, e.Subjects = datatype.AuthModeGroup, []uint64{1} }
	invalid := map[string]func(e *contract.ACLEntry){
		"auth mode none":           func(e *contract.ACLEntry) { e.AuthMode = datatype.AuthModeNone },
		"auth mode internal":       func(e *contract.ACLEntry) { e.AuthMode = datatype.AuthModeInternal },
		"auth mode unknown":        func(e *contract.ACLEntry) { e.AuthMode = datatype.AuthModeGroup + 1 },
		"auth mode PASE":           func(e *contract.ACLEntry) { e.AuthMode = datatype.AuthModePASE },
		"group with Administer":    func(e *contract.ACLEntry) { group(e); e.Privilege = datatype.PrivilegeAdminister },
		"group 0":                  func(e *contract.ACLEntry) { group(e); e.Subjects = []uint64{0} },
		"privilege 0":              func(e *contract.ACLEntry) { e.Privilege = 0 },
		"privilege 6":              func(e *contract.ACLEntry) { e.Privilege = 6 },
		"subject 0":                func(e *contract.ACLEntry) { e.Subjects = []uint64{0} },
		"CAT subject of version 0": func(e *contract.ACLEntry) { e.Subjects = []uint64{0xFFFF_FFFD_0001_0000} },
		"five subjects":            func(e *contract.ACLEntry) { e.Subjects = []uint64{1, 2, 3, 4, 5} },
		"target of endpoint and device type": func(e *contract.ACLEntry) {
			ep, dt := datatype.EndpointNumber(1), datatype.DeviceTypeID(0x0100)
			e.Targets = []contract.ACLTarget{{Endpoint: &ep, DeviceType: &dt}}
		},
		"empty target": func(e *contract.ACLEntry) { e.Targets = []contract.ACLTarget{{}} },
		"five targets": func(e *contract.ACLEntry) { e.Targets = slices.Repeat(e.Targets, 5) },
	}
	for name, mutate := range invalid {
		e := valid
		mutate(&e)
		if added, err := r.a.EnsureEntry(ctx, e); err == nil || added {
			t.Errorf("%s: EnsureEntry = %v, %v; want refused with an error", name, added, err)
		}
	}
	after, err := r.st.ListACL(ctx, r.committed)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) || r.a.MatterDataVersion() != v0 {
		t.Fatalf("a refused entry changed the ACL (%+v -> %+v) or the DataVersion", before, after)
	}
	for _, m := range []datatype.AuthMode{datatype.AuthModeCASE, datatype.AuthModeGroup} {
		for p := datatype.PrivilegeView; p <= datatype.PrivilegeAdminister; p++ {
			if m == datatype.AuthModeGroup && p == datatype.PrivilegeAdminister {
				continue // refused above
			}
			e := valid
			e.AuthMode, e.Privilege = m, p
			if _, err := r.a.EnsureEntry(ctx, e); err != nil {
				t.Errorf("auth mode %v privilege %d refused: %v", m, p, err)
			}
		}
	}
}

// TestAccessControlEnsureEntryPastTheFabricsLimit: a fabric whose
// administrator used all AccessControlEntriesPerFabric entries still gets
// the node's own entry, as the fifth: matter.js stores a local entry without
// counting, and without it the served requestor or provider would refuse its
// peers.
func TestAccessControlEnsureEntryPastTheFabricsLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newEnsureRig(t)
	list := make([]store.ACLEntry, 4)
	for i := range list {
		list[i] = store.ACLEntry{FabricIndex: r.committed, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{uint64(i) + 0x1001}}
	}
	if err := r.st.ReplaceACL(ctx, r.committed, list); err != nil {
		t.Fatal(err)
	}
	if added, err := r.a.EnsureEntry(ctx, contractACLEntry(operateEntry(r.committed, 1, 0x0029))); err != nil || !added {
		t.Fatalf("EnsureEntry on a full list = %v, %v; want stored", added, err)
	}
	if acl, err := r.st.ListACL(ctx, r.committed); err != nil || len(acl) != 5 {
		t.Fatalf("ACL = %d entries, %v; want 5", len(acl), err)
	}
}
