// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/wrapseam"

	"thingfabric.dev/go-fabric/cluster/spec"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// TestTypedBindingServer drives core.Binding through its typed server and
// its optional interfaces: the host sets the list (SetAttributes — the
// typed Patch has no field for the fabric-scoped list) and the observers
// hear it, a handler and an event are refused (the cluster has neither),
// and OnWrite vetoes a controller write before it is stored.
func TestTypedBindingServer(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	s := wrapseam.Wrap[bindingdef.Server](b)
	var changes []string
	stop := b.OnChange(func(_ context.Context, fabric datatype.FabricIndex, added, removed []bindingdef.TargetStruct) {
		for _, a := range added {
			changes = append(changes, "+"+core.BindingKey(a))
		}
		for _, r := range removed {
			changes = append(changes, "-"+core.BindingKey(r))
		}
	})
	defer stop()

	// The host's own change: stored and told, every fabric's entries as
	// given.
	set := []bindingdef.TargetStruct{{Node: new(datatype.NodeID(7)), Endpoint: new(datatype.EndpointNumber(1)), FabricIndex: 1}, {Group: new(datatype.GroupID(3)), FabricIndex: 2}}
	if err := b.SetAttributes(context.Background(), specbase.Values{bindingdef.AttrBinding: set}); err != nil {
		t.Fatal(err)
	}
	if got := coreEntries(b); !reflect.DeepEqual(got, set) {
		t.Errorf("entries %+v", got)
	}
	if !slices.Equal(changes, []string{"+1/7//1/", "+2//3//"}) {
		t.Errorf("changes %v", changes)
	}
	// The generated form is checked against the definition: a group 0 is
	// refused and nothing changes.
	bad := []bindingdef.TargetStruct{{Group: new(datatype.GroupID(0)), FabricIndex: 1}}
	if err := b.SetAttributes(context.Background(), specbase.Values{bindingdef.AttrBinding: bad}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("an invalid list: %v", err)
	}
	if got := coreEntries(b); len(got) != 2 {
		t.Errorf("a refused list changed the entries: %+v", got)
	}
	if err := s.Set(context.Background(), bindingdef.Patch{}); err != nil {
		t.Errorf("an empty patch: %v", err)
	}
	if err := b.SetAttributes(context.Background(), specbase.Values{0xFFFC: uint32(0)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("FeatureMap: %v, want ErrNotServed", err)
	}

	if err := b.Handle(0x00, nil); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("Handle: %v, want ErrNotAccepted", err)
	}
	if err := b.EmitEvent(context.Background(), 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("EmitEvent: %v, want ErrNotEmitted", err)
	}

	// A controller write on fabric 1: the veto sees the entries as they
	// would be stored, the fabric stamped, and refuses one.
	refusal := spec.Errorf(contract.StatusConstraintError, "the host refuses node 9")
	var seen [][]bindingdef.TargetStruct
	b.SetBeforeWrite(func(_ context.Context, attrID datatype.AttributeID, value any) error {
		list, _ := value.([]bindingdef.TargetStruct)
		seen = append(seen, list)
		if attrID == bindingdef.AttrBinding && len(list) > 0 && list[0].Node != nil && *list[0].Node == 9 {
			return refusal
		}
		return nil
	})
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	write := []bindingdef.TargetStruct{{Node: new(datatype.NodeID(9)), Endpoint: new(datatype.EndpointNumber(2)), FabricIndex: 5}}
	if _, err := b.MatterWrite(ctx, bindingdef.AttrBinding, write); !errors.Is(err, refusal) {
		t.Errorf("a vetoed write: %v", err)
	}
	if got := coreEntries(b); !reflect.DeepEqual(got, set) {
		t.Errorf("a vetoed write stored %+v", got)
	}
	write[0].Node = new(datatype.NodeID(8))
	if _, err := b.MatterWrite(ctx, bindingdef.AttrBinding, write); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0][0].FabricIndex != 1 || *seen[1][0].Node != 8 {
		t.Errorf("the veto saw %+v", seen)
	}
	want := []bindingdef.TargetStruct{{Group: new(datatype.GroupID(3)), FabricIndex: 2}, {Node: new(datatype.NodeID(8)), Endpoint: new(datatype.EndpointNumber(2)), FabricIndex: 1}}
	if got := coreEntries(b); !reflect.DeepEqual(got, want) {
		t.Errorf("entries after the write %+v, want %+v", got, want)
	}
}
