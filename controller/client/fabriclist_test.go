// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package client_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
)

// TestUpdateFabricScopedList (review #105): the typed read-modify-write
// of a fabric-scoped list reads the fabric's ACL in its generated type,
// writes the list update returns — the entries without their FabricIndex,
// which the device fills in from the accessing fabric — and leaves the
// list as it is when update fails or the read reports no list.
func TestUpdateFabricScopedList(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	pair := site.UncommissionedPair(fabrictest.PairOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	n, err := pair.Controller.CommissionNode(ctx, pair.Device, client.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	acl := client.AttributeAt(0, acldef.ClusterID, acldef.AttrAcl)
	read := func() []acldef.AccessControlEntryStruct {
		t.Helper()
		var got []acldef.AccessControlEntryStruct
		if err := client.UpdateFabricScopedList(ctx, n, acl, func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
			got = es
			return nil, errStop
		}); !errors.Is(err, errStop) {
			t.Fatalf("read: %v", err)
		}
		return got
	}
	before := read()
	if len(before) != 1 || before[0].Privilege != acldef.AccessControlEntryPrivilegeAdminister || !before[0].FabricIndex.IsValid() {
		t.Fatalf("commissioned ACL %+v, want the administrator's entry", before)
	}
	fabric := before[0].FabricIndex

	// The new entry names a FabricIndex of no fabric: it is not sent, the
	// device sets the accessing fabric's.
	operate := acldef.AccessControlEntryStruct{
		Privilege: acldef.AccessControlEntryPrivilegeOperate, AuthMode: acldef.AccessControlEntryAuthModeCase,
		Subjects: spec.ValueOf([]uint64{0x1234}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 200,
	}
	if err := client.UpdateFabricScopedList(ctx, n, acl, func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
		return append(es, operate), nil
	}); err != nil {
		t.Fatal(err)
	}
	after := read()
	if len(after) != 2 || after[1].Privilege != acldef.AccessControlEntryPrivilegeOperate {
		t.Fatalf("ACL after the write %+v, want the administrator's entry and the new one", after)
	}
	for i, e := range after {
		if e.FabricIndex != fabric {
			t.Errorf("entry %d FabricIndex %d, want the accessing fabric's %d", i, e.FabricIndex, fabric)
		}
	}

	// A read that reports no list writes nothing.
	missing := client.AttributeAt(0, acldef.ClusterID, 0x7F00)
	called := false
	err = client.UpdateFabricScopedList(ctx, n, missing, func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
		called = true
		return es, nil
	})
	if !errors.Is(err, client.ErrNoList) || called {
		t.Errorf("no list: %v (update called %v), want ErrNoList without update", err, called)
	}

	// An entry the device refuses is the write's error: a PASE entry is no
	// ACL entry a client may write.
	pase := operate
	pase.AuthMode = acldef.AccessControlEntryAuthModePase
	if err := client.UpdateFabricScopedList(ctx, n, acl, func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
		return append(es, pase), nil
	}); err == nil {
		t.Error("a refused entry wrote without an error")
	}
	if got := read(); len(got) != 2 {
		t.Errorf("ACL after the refused write %+v, want it unchanged", got)
	}

	// Entries that do not decode as T write nothing: the ACL read as
	// Binding targets (its Subjects list is no Endpoint).
	if err := client.UpdateFabricScopedList(ctx, n, acl, func(es []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
		t.Error("update called with entries that did not decode")
		return es, nil
	}); err == nil {
		t.Error("ACL entries decoded as Binding targets")
	}

	// A read that fails writes nothing.
	gone, stop := context.WithCancel(ctx)
	stop()
	if err := client.UpdateFabricScopedList(gone, n, acl, func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
		t.Error("update called after a failed read")
		return es, nil
	}); err == nil {
		t.Error("a cancelled read updated the list")
	}
}

var errStop = errors.New("stop")
