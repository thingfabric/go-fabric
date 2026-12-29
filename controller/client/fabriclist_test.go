// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestUpdateFabricScopedList: the typed read-modify-write of a
// fabric-scoped list reads the fabric's ACL in its generated type, writes
// the list update returns — the entries without their FabricIndex, which
// the device fills in from the accessing fabric — and leaves the list as
// it is when update fails or the read reports no list.
func TestUpdateFabricScopedList(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	pair := site.UncommissionedPair(fabrictest.PairOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	n, err := pair.Controller.CommissionNode(ctx, pair.Device, client.CommissionOptions{OnAttestationFailure: unjudged})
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

// TestUpdateFabricScopedListIsConditional: the write carries the
// DataVersion the read reported, so a change another write made in
// between is refused with DATA_VERSION_MISMATCH rather than
// overwritten; a Binding list goes in chunks and is replaced whole; a
// path that names no attribute, and a read of a scalar, write nothing.
func TestUpdateFabricScopedListIsConditional(t *testing.T) {
	t.Parallel()
	sw, err := device.NewOnOffLightSwitch(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("switch"), Name: "switch"})
	if err != nil {
		t.Fatal(err)
	}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	pair := site.UncommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{sw}}})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	n, err := pair.Controller.CommissionNode(ctx, pair.Device, client.CommissionOptions{OnAttestationFailure: unjudged})
	if err != nil {
		t.Fatal(err)
	}
	ep, _ := sw.EndpointNumber()
	binding := client.AttributeAt(ep, bindingdef.ClusterID, bindingdef.AttrBinding)
	target := func(e datatype.EndpointNumber) bindingdef.TargetStruct {
		node := datatype.NodeID(0x77)
		return bindingdef.TargetStruct{Node: &node, Endpoint: &e}
	}
	add := func(es []bindingdef.TargetStruct, e datatype.EndpointNumber) []bindingdef.TargetStruct {
		return append(es, target(e))
	}
	// Two entries through the chunked write.
	if err := client.UpdateFabricScopedList(ctx, n, binding, func(es []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
		return add(add(es, 1), 2), nil
	}); err != nil {
		t.Fatalf("chunked write: %v", err)
	}
	// A change between the read and the write: the conditional write fails.
	err = client.UpdateFabricScopedList(ctx, n, binding, func(es []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
		if err := client.UpdateFabricScopedList(ctx, n, binding, func(inner []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
			return add(inner, 3), nil
		}); err != nil {
			t.Fatalf("the interleaved write: %v", err)
		}
		return add(es, 4), nil
	})
	if se, ok := errors.AsType[*client.StatusError](err); !ok || se.Status != contract.StatusDataVersionMismatch {
		t.Fatalf("the stale write: %v, want DATA_VERSION_MISMATCH", err)
	}
	var got []bindingdef.TargetStruct
	_ = client.UpdateFabricScopedList(ctx, n, binding, func(es []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
		got = es
		return nil, errStop
	})
	if len(got) != 3 || *got[2].Endpoint != 3 {
		t.Fatalf("Binding %+v, want the entries 1, 2 and the interleaved 3", got)
	}

	// No attribute named, and a scalar read: nothing written.
	if err := client.UpdateFabricScopedList(ctx, n, client.ClusterAt(ep, bindingdef.ClusterID), func(es []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
		return es, nil
	}); !errors.Is(err, client.ErrMalformedRequest) {
		t.Errorf("cluster path: %v, want ErrMalformedRequest", err)
	}
	revision := client.AttributeAt(ep, bindingdef.ClusterID, 0xFFFD)
	if err := client.UpdateFabricScopedList(ctx, n, revision, func(es []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
		return es, nil
	}); !errors.Is(err, client.ErrNoList) {
		t.Errorf("scalar: %v, want ErrNoList", err)
	}
}
