// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// emitterFunc is a contract.EventEmitter made of a function.
type emitterFunc func(payload any)

// ctxEmitter is an emitter whose hook gets the context as well.
type ctxEmitter func(ctx context.Context, payload any)

func (f ctxEmitter) MatterEmitEvent(ctx context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, payload any, _ contract.EventPriority) {
	f(ctx, payload)
}

func (f emitterFunc) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, payload any, _ contract.EventPriority) {
	f(payload)
}

// orderedACL is a server of fabric 3 with its administrator, and the
// context of that administrator's writes.
func orderedACL(t *testing.T) (*AccessControl, context.Context) {
	t.Helper()
	const fabric = 3
	a, err := NewAccessControl(t.Context(), AccessControlConfig{Version: versiontest.Profile(), Store: &dropACLStore{
		acl: map[uint8][]store.ACLEntry{fabric: {dropAdmin(fabric)}}, fabrics: []datatype.FabricIndex{fabric},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return a, contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true, NodeID: 1})
}

// aclOf is a written list of one entry per subject.
func aclOf(subjects ...uint64) []acldef.AccessControlEntryStruct {
	out := make([]acldef.AccessControlEntryStruct, 0, len(subjects))
	for _, s := range subjects {
		out = append(out, acldef.AccessControlEntryStruct{
			Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{s}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 3,
		})
	}
	return out
}

// TestAccessControlHookMayChangeTheACL: an event hook that has the node
// write its own entry returns, and so does the write whose event it heard:
// no callback runs under the server's write lock.
func TestAccessControlHookMayChangeTheACL(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, ctx := orderedACL(t)
		added := false
		a.SetMatterEventEmitter(emitterFunc(func(any) {
			if added {
				return
			}
			added = true
			ok, err := a.EnsureEntry(context.Background(), contract.ACLEntry{FabricIndex: 3, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{0x99}})
			if !ok || err != nil {
				t.Errorf("EnsureEntry from the hook: %t, %v", ok, err)
			}
		}))
		if _, err := a.MatterWrite(ctx, acldef.AttrAcl, aclOf(0x4003)); err != nil {
			t.Fatal(err)
		}
		if !added {
			t.Error("the write emitted no event")
		}
	})
}

// TestAccessControlEventsLeaveInTheOrderOfTheWrites: while the hook holds up
// the event of one write, a second write is stored; its events follow the
// first's, and neither write is settled, as the dispatcher has a peer's request
// wait for it, before its events have left.
func TestAccessControlEventsLeaveInTheOrderOfTheWrites(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, ctx := orderedACL(t)
		gate, first := make(chan struct{}), true
		var got []uint64
		a.SetMatterEventEmitter(emitterFunc(func(payload any) {
			if first {
				first = false
				<-gate
			}
			got = append(got, payload.(acldef.AccessControlEntryChangedEvent).LatestValue.Value.Subjects.Value[0])
		}))
		returned := [2]bool{}
		write := func(i int, subject uint64) {
			if _, err := a.MatterWrite(ctx, acldef.AttrAcl, aclOf(subject)); err != nil {
				t.Error(err)
			}
			a.SettleChanges(ctx)
			returned[i] = true
		}
		go write(0, 0x4003)
		synctest.Wait()
		go write(1, 0x2003)
		synctest.Wait()
		if rows, _ := a.store.ListACL(ctx, 3); len(rows) != 1 || rows[0].Subjects[0] != 0x2003 {
			t.Errorf("the second write waits for the first one's hook: rows %+v", rows)
		}
		if returned[0] || returned[1] {
			t.Errorf("returned %v before the events left", returned)
		}
		close(gate)
		synctest.Wait()
		if !returned[0] || !returned[1] || !reflect.DeepEqual(got, []uint64{0x4003, 0x2003}) {
			t.Errorf("returned %v, events of %#x, want both writes' in their order", returned, got)
		}
	})
}

// TestAnACLWriteDoesNotWaitForAnotherWritesHook: while the hook holds up the event
// of one write, the write of another peer is stored and returns; what waits for its
// event is SettleChanges, which the dispatcher bounds.
func TestAnACLWriteDoesNotWaitForAnotherWritesHook(t *testing.T) {
	t.Parallel()
	for _, w := range []struct {
		name  string
		attr  datatype.AttributeID
		value any
	}{
		{"Acl", acldef.AttrAcl, aclOf(0x2003)},
		{"Extension", acldef.AttrExtension, []acldef.AccessControlExtensionStruct{{Data: []byte{0x17, 0x18}, FabricIndex: 3}}},
	} {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a, ctx := orderedACL(t)
				gate, told := make(chan struct{}), 0
				a.SetMatterEventEmitter(emitterFunc(func(any) {
					<-gate
					told++
				}))
				go func() { _, _ = a.MatterWrite(ctx, acldef.AttrAcl, aclOf(0x4003)) }()
				synctest.Wait()
				returned, settled := false, false
				go func() {
					if moved, err := a.MatterWrite(ctx, w.attr, w.value); err != nil || len(moved) != 1 {
						t.Errorf("the write moved %v, %v", moved, err)
					}
					returned = true
					a.SettleChanges(ctx)
					settled = true
				}()
				synctest.Wait()
				if !returned || settled {
					t.Errorf("while the hook blocks: returned %t, settled %t, want true, false", returned, settled)
				}
				close(gate)
				synctest.Wait()
				if !settled || told != 2 {
					t.Errorf("after it: settled %t, %d events; want true, 2", settled, told)
				}
			})
		})
	}
}

// TestDropOfAFabricWaitsForNoHook: a hook that holds up the event of a write
// holds up no removal of the fabric.
func TestDropOfAFabricWaitsForNoHook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, ctx := orderedACL(t)
		gate := make(chan struct{})
		a.SetMatterEventEmitter(emitterFunc(func(any) { <-gate }))
		go func() { _, _ = a.MatterWrite(ctx, acldef.AttrAcl, aclOf(0x4003)) }()
		synctest.Wait()
		if err := a.MatterDropFabric(context.Background(), 3); err != nil {
			t.Error(err)
		}
		close(gate)
	})
}

// TestAccessControlHookMayUseTheContextItWasHanded: a hook that writes the
// Acl, or drops the fabric, with the context it was handed does not wait for
// itself, and what was queued is told behind the event it hears.
func TestAccessControlHookMayUseTheContextItWasHanded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		do   func(a *AccessControl, ctx context.Context) error
		want []uint64
	}{
		{"write", func(a *AccessControl, ctx context.Context) error {
			_, err := a.MatterWrite(ctx, acldef.AttrAcl, aclOf(0x5003, 0x2003))
			return err
		}, []uint64{0x4003, 0x2003, 0x5003, 0x2003}}, // two entries of each write
		{"drop", func(a *AccessControl, ctx context.Context) error { return a.MatterDropFabric(ctx, 3) }, []uint64{0x4003, 0x2003}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a, ctx := orderedACL(t)
				var told []uint64
				a.SetMatterEventEmitter(ctxEmitter(func(ctx context.Context, payload any) {
					told = append(told, payload.(acldef.AccessControlEntryChangedEvent).LatestValue.Value.Subjects.Value[0])
					if len(told) == 1 {
						if err := c.do(a, ctx); err != nil {
							t.Error(err)
						}
					}
				}))
				if _, err := a.MatterWrite(ctx, acldef.AttrAcl, aclOf(0x4003, 0x2003)); err != nil {
					t.Error(err)
				}
				if !slices.Equal(told, c.want) {
					t.Errorf("told %#x, want %#x", told, c.want)
				}
			})
		})
	}
}

// storeOrder records the subject of each list stored; the server's write
// lock orders the calls.
type storeOrder struct {
	ACLStoreFacade
	subjects []uint64
}

func (s *storeOrder) ReplaceACL(ctx context.Context, f datatype.FabricIndex, e []store.ACLEntry) error {
	s.subjects = append(s.subjects, e[0].Subjects[0])
	return s.ACLStoreFacade.ReplaceACL(ctx, f, e)
}

// TestAccessControlConcurrentWritesTellInStoreOrder: of writes made at once,
// the events are told in the order the store took the entries, and each
// write's own before it is settled.
func TestAccessControlConcurrentWritesTellInStoreOrder(t *testing.T) {
	t.Parallel()
	a, ctx := orderedACL(t)
	order := &storeOrder{ACLStoreFacade: a.store}
	a.store = order
	var (
		mu   sync.Mutex
		told []uint64
	)
	a.SetMatterEventEmitter(emitterFunc(func(payload any) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, payload.(acldef.AccessControlEntryChangedEvent).LatestValue.Value.Subjects.Value[0])
	}))
	start := make(chan struct{})
	var writes sync.WaitGroup
	for i := range uint64(64) {
		writes.Go(func() {
			<-start
			subject := 0x2000 + i
			if _, err := a.MatterWrite(ctx, acldef.AttrAcl, aclOf(subject)); err != nil {
				t.Error(err)
			}
			a.SettleChanges(ctx)
			mu.Lock()
			defer mu.Unlock()
			if !slices.Contains(told, subject) {
				t.Errorf("the write of %#x was settled before its event", subject)
			}
		})
	}
	close(start)
	writes.Wait()
	if len(told) != 64 || !slices.Equal(told, order.subjects) {
		t.Errorf("told   %#x\nstored %#x", told, order.subjects)
	}
}

// TestSameACLGrant holds the comparison of two stored entries to that of
// their wire forms, field by field.
func TestSameACLGrant(t *testing.T) {
	t.Parallel()
	entries := make([]store.ACLEntry, 0, 19)
	entries = append(entries,
		store.ACLEntry{FabricIndex: 1, Privilege: 5, AuthMode: 2},
		store.ACLEntry{FabricIndex: 2, Privilege: 5, AuthMode: 2},
		store.ACLEntry{FabricIndex: 1, Privilege: 3, AuthMode: 2},
		store.ACLEntry{FabricIndex: 1, Privilege: 5, AuthMode: 3},
		store.ACLEntry{ID: 7, Position: 2, FabricIndex: 1, Privilege: 5, AuthMode: 2, Subjects: []uint64{}, Targets: []store.ACLTarget{}},
	)
	for _, subjects := range [][]uint64{{1}, {1}, {2}, {1, 2}, {2, 1}} {
		entries = append(entries, store.ACLEntry{FabricIndex: 1, Privilege: 5, AuthMode: 2, Subjects: subjects})
	}
	for _, targets := range [][]store.ACLTarget{
		{{Cluster: new(datatype.ClusterID(6))}},
		{{Cluster: new(datatype.ClusterID(6))}},
		{{Cluster: new(datatype.ClusterID(8))}},
		{{Endpoint: new(datatype.EndpointNumber(6))}},
		{{DeviceType: new(datatype.DeviceTypeID(6))}},
		{{Cluster: new(datatype.ClusterID(0))}},
		{{}},
		{{Cluster: new(datatype.ClusterID(6)), Endpoint: new(datatype.EndpointNumber(1))}},
		{{Cluster: new(datatype.ClusterID(6))}, {Endpoint: new(datatype.EndpointNumber(1))}},
	} {
		entries = append(entries, store.ACLEntry{FabricIndex: 1, Privilege: 5, AuthMode: 2, Targets: targets})
	}
	for _, a := range entries {
		for _, b := range entries {
			if got, want := sameACLGrant(a, b), reflect.DeepEqual(aclEntryStruct(a), aclEntryStruct(b)); got != want {
				t.Errorf("sameACLGrant(%+v, %+v) = %t, want %t", a, b, got, want)
			}
		}
	}
}

// TestDropOfAFabricWhoseExtensionWasEmptied: an Extension written empty is
// none, so the fabric's removal takes nothing out of the attribute.
func TestDropOfAFabricWhoseExtensionWasEmptied(t *testing.T) {
	t.Parallel()
	a, ctx := orderedACL(t)
	for _, list := range [][]acldef.AccessControlExtensionStruct{{{Data: []byte{0x17, 0x18}, FabricIndex: 3}}, {}} {
		if _, err := a.MatterWrite(ctx, acldef.AttrExtension, list); err != nil {
			t.Fatal(err)
		}
	}
	if held := a.MatterHeldFabrics(); len(held) != 0 {
		t.Errorf("held fabrics %v, want none", held)
	}
	a.OnAttributeChange(func(_ context.Context, c contract.Change) { t.Errorf("the drop reported %+v", c) })
	if err := a.MatterDropFabric(t.Context(), 3); err != nil {
		t.Fatal(err)
	}
}
