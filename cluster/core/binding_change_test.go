// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// bindingChange is one OnChange call.
type bindingChange struct {
	fabric         datatype.FabricIndex
	added, removed []string
}

type changeRecorder struct {
	mu  sync.Mutex
	got []bindingChange
}

func (r *changeRecorder) fn(_ context.Context, fabric datatype.FabricIndex, added, removed []bindingdef.TargetStruct) {
	keys := func(l []bindingdef.TargetStruct) []string {
		out := make([]string, 0, len(l))
		for _, t := range l {
			out = append(out, core.BindingKey(t))
		}
		return out
	}
	r.mu.Lock()
	r.got = append(r.got, bindingChange{fabric, keys(added), keys(removed)})
	r.mu.Unlock()
}

func (r *changeRecorder) take() []bindingChange {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.got
	r.got = nil
	return out
}

// fabricCtx is the context of a write on a session of fabric, as the
// bridge stamps it (bridge/receive_dispatch.go, writeSubject).
func fabricCtx(fabric datatype.FabricIndex) context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric})
}

// TestBindingKey pins BindingKey to matter.js BindingManager.entryKey
// (BindingManager.ts:697-701): fabric/node/group/endpoint/cluster, an
// absent field empty.
func TestBindingKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		t    bindingdef.TargetStruct
		want string
	}{
		{bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(6))}, "1/2//1/6"},
		{bindingdef.TargetStruct{FabricIndex: 3, Group: new(datatype.GroupID(0x10))}, "3//16//"},
		{bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1))}, "1/2//1/"},
	}
	for _, c := range cases {
		if got := core.BindingKey(c.t); got != c.want {
			t.Errorf("%+v: %q, want %q", c.t, got, c.want)
		}
	}
}

// TestBindingOnChange: a committed write reports, per fabric, the entries
// added and removed by key; a changed entry is one removed and one added
// (BindingServer.ts:127-157). A refused write reports nothing; a stopped
// observer hears nothing.
func TestBindingOnChange(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	r := &changeRecorder{}
	stop := b.OnChange(r.fn)
	ctx := fabricCtx(1)
	e1 := bindingdef.TargetStruct{Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(6))}
	e2 := bindingdef.TargetStruct{Node: new(datatype.NodeID(3)), Endpoint: new(datatype.EndpointNumber(2)), Cluster: new(datatype.ClusterID(6))}

	// Add two.
	if _, err := b.MatterWrite(ctx, 0, []bindingdef.TargetStruct{e1, e2}); err != nil {
		t.Fatal(err)
	}
	if got := r.take(); !slices.EqualFunc(got, []bindingChange{{1, []string{"1/2//1/6", "1/3//2/6"}, nil}}, eqChange) {
		t.Fatalf("add: %+v", got)
	}
	// The same list again: nothing changed.
	if _, err := b.MatterWrite(ctx, 0, []bindingdef.TargetStruct{e1, e2}); err != nil {
		t.Fatal(err)
	}
	if got := r.take(); len(got) != 0 {
		t.Fatalf("unchanged: %+v", got)
	}
	// Remove one, change the other (its endpoint): remove + add.
	e1b := e1
	e1b.Endpoint = new(datatype.EndpointNumber(3))
	if _, err := b.MatterWrite(ctx, 0, []bindingdef.TargetStruct{e1b}); err != nil {
		t.Fatal(err)
	}
	if got := r.take(); !slices.EqualFunc(got, []bindingChange{{1, []string{"1/2//3/6"}, []string{"1/2//1/6", "1/3//2/6"}}}, eqChange) {
		t.Fatalf("change: %+v", got)
	}
	// A refused write (a session without a fabric, a value of the wrong
	// type) leaves the list and tells nobody.
	if _, err := b.MatterWrite(fabricCtx(0), 0, []bindingdef.TargetStruct{e2}); err == nil {
		t.Fatal("a write without a fabric succeeded")
	}
	if _, err := b.MatterWrite(ctx, 0, "nope"); err == nil {
		t.Fatal("a write of the wrong type succeeded")
	}
	if got := r.take(); len(got) != 0 {
		t.Fatalf("a refused write reported %+v", got)
	}
	if got := coreEntries(b); len(got) != 1 || core.BindingKey(got[0]) != "1/2//3/6" {
		t.Fatalf("entries after refused writes %+v", got)
	}
	stop()
	if _, err := b.MatterWrite(ctx, 0, []bindingdef.TargetStruct{}); err != nil {
		t.Fatal(err)
	}
	if got := r.take(); len(got) != 0 {
		t.Fatalf("a stopped observer heard %+v", got)
	}
}

func eqChange(a, b bindingChange) bool {
	return a.fabric == b.fabric && slices.Equal(a.added, b.added) && slices.Equal(a.removed, b.removed)
}

// TestBindingFabricScopedWrite: a write on a session replaces that
// fabric's entries only, each stamped with the accessing fabric whatever it
// carried (AttributeWriteResponse.ts:477-484); a session without a fabric
// is UNSUPPORTED_ACCESS (:255-258); a fabric-filtered read lists the
// accessing fabric's entries, an unfiltered one every fabric's.
func TestBindingFabricScopedWrite(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	r := &changeRecorder{}
	b.OnChange(r.fn)
	if _, err := b.MatterWrite(fabricCtx(1), 0, []bindingdef.TargetStruct{{Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1)), FabricIndex: 9}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.MatterWrite(fabricCtx(2), 0, []bindingdef.TargetStruct{{Group: new(datatype.GroupID(7))}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.MatterWrite(fabricCtx(1), 0, []bindingdef.TargetStruct{{Node: new(datatype.NodeID(4)), Endpoint: new(datatype.EndpointNumber(1))}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"2//7//", "1/4//1/"}
	entries := coreEntries(b)
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, core.BindingKey(e))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("entries %v, want %v", got, want)
	}
	if ch := r.take(); !slices.EqualFunc(ch, []bindingChange{
		{1, []string{"1/2//1/"}, nil},
		{2, []string{"2//7//"}, nil},
		{1, []string{"1/4//1/"}, []string{"1/2//1/"}},
	}, eqChange) {
		t.Fatalf("changes %+v", ch)
	}
	var sce im.StatusCodeError
	if _, err := b.MatterWrite(fabricCtx(0), 0, []bindingdef.TargetStruct{}); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedAccess {
		t.Fatalf("no-fabric write: %v", err)
	}
	v, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}), 0)
	if l := v.([]bindingdef.TargetStruct); len(l) != 1 || *l[0].Group != 7 {
		t.Fatalf("filtered read %+v", l)
	}
	v, _ = b.MatterRead(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}), 0)
	if l := v.([]bindingdef.TargetStruct); len(l) != 2 {
		t.Fatalf("unfiltered read %+v", l)
	}
	// A local write (no request) replaces every fabric's entries.
	if _, err := b.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0, []bindingdef.TargetStruct{{Node: new(datatype.NodeID(5)), Endpoint: new(datatype.EndpointNumber(1)), FabricIndex: 3}}); err != nil {
		t.Fatal(err)
	}
	if ch := r.take(); !slices.EqualFunc(ch, []bindingChange{
		{1, nil, []string{"1/4//1/"}},
		{2, nil, []string{"2//7//"}},
		{3, []string{"3/5//1/"}, nil},
	}, eqChange) {
		t.Fatalf("local write changes %+v", ch)
	}
}

// TestBindingGeneratedValue: the generated TargetStruct the definition
// decodes is accepted, stamped with the accessing fabric and judged by the
// definition: a Group below its "min 1" is CONSTRAINT_ERROR.
func TestBindingGeneratedValue(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	node, ep, cl := datatype.NodeID(2), datatype.EndpointNumber(1), datatype.ClusterID(6)
	if _, err := b.MatterWrite(fabricCtx(4), 0, []bindingdef.TargetStruct{{Node: &node, Endpoint: &ep, Cluster: &cl}}); err != nil {
		t.Fatal(err)
	}
	if got := coreEntries(b); len(got) != 1 || core.BindingKey(got[0]) != "4/2//1/6" {
		t.Fatalf("entries %+v", got)
	}
	zero := datatype.GroupID(0)
	var sce im.StatusCodeError
	_, err := b.MatterWrite(fabricCtx(4), 0, []bindingdef.TargetStruct{{Group: &zero}})
	if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusConstraintError {
		t.Fatalf("group 0: %v", err)
	}
}

// TestBindingRemoveFabric: a removed fabric's entries go and the observers
// hear it (computeFabricScopedUpdate, FabricScopedDataHandler.ts:58-72;
// sanitizeAttributeData, FabricScopedDataHandler.ts:82-97); another fabric's stay.
func TestBindingRemoveFabric(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	if _, err := b.MatterWrite(fabricCtx(1), 0, []bindingdef.TargetStruct{{Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1))}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.MatterWrite(fabricCtx(2), 0, []bindingdef.TargetStruct{{Group: new(datatype.GroupID(3))}}); err != nil {
		t.Fatal(err)
	}
	r := &changeRecorder{}
	b.OnChange(r.fn)
	if err := b.MatterDropFabric(context.Background(), 1); err != nil {
		t.Error(err)
	}
	if err := b.MatterDropFabric(context.Background(), 7); err != nil { // none: no call
		t.Error(err)
	}
	if got := r.take(); !slices.EqualFunc(got, []bindingChange{{1, nil, []string{"1/2//1/"}}}, eqChange) {
		t.Fatalf("changes %+v", got)
	}
	if got := coreEntries(b); len(got) != 1 || got[0].FabricIndex != 2 {
		t.Fatalf("entries %+v", got)
	}
}

// TestBindingOrigins is the origin audit of the Binding server: a
// controller's write of the list reaches the attribute listeners —
// device.Device.OnChanged and the bridge — from OriginControllerWrite,
// the host's SetAttributes from OriginHostSet, a removed fabric's entries
// from OriginUnknown; a write of the same list reports nothing.
func TestBindingOrigins(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	var mu sync.Mutex
	var got []contract.Change
	b.OnAttributeChange(func(_ context.Context, c contract.Change) {
		mu.Lock()
		got = append(got, c)
		mu.Unlock()
	})
	take := func() []contract.Change {
		mu.Lock()
		defer mu.Unlock()
		out := got
		got = nil
		return out
	}
	e1 := bindingdef.TargetStruct{Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(6))}
	ctx := contract.WithOrigin(fabricCtx(1), contract.OriginControllerWrite)
	if _, err := b.MatterWrite(ctx, 0, []bindingdef.TargetStruct{e1}); err != nil {
		t.Fatal(err)
	}
	want := func(step string, origin contract.Origin) {
		t.Helper()
		if c := take(); len(c) != 1 || c[0].Origin != origin || !slices.Equal(c[0].Attributes, []datatype.AttributeID{bindingdef.AttrBinding}) {
			t.Errorf("%s: changes %+v, want one of Binding from %v", step, c, origin)
		}
	}
	want("controller write", contract.OriginControllerWrite)
	if _, err := b.MatterWrite(ctx, 0, []bindingdef.TargetStruct{e1}); err != nil {
		t.Fatal(err)
	}
	if c := take(); len(c) != 0 {
		t.Errorf("the same list again: %+v", c)
	}
	e2 := bindingdef.TargetStruct{Node: new(datatype.NodeID(3)), Endpoint: new(datatype.EndpointNumber(2)), Cluster: new(datatype.ClusterID(6)), FabricIndex: 2}
	if err := b.SetAttributes(context.Background(), specbase.Values{bindingdef.AttrBinding: []bindingdef.TargetStruct{{Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(6)), FabricIndex: 1}, e2}}); err != nil {
		t.Fatal(err)
	}
	want("host set", contract.OriginHostSet)
	if err := b.MatterDropFabric(context.Background(), 2); err != nil {
		t.Error(err)
	}
	want("fabric removed", contract.OriginUnknown)
}

// coreEntries is b's entries in core's presence-flag form, for comparing
// with bindingdef.TargetStruct literals.
func coreEntries(b interface {
	Entries() []bindingdef.TargetStruct
},
) []bindingdef.TargetStruct {
	return b.Entries()
}

// TestAPanickingBindingObserverStopsNobody: the write stands and the other
// observers are told.
func TestAPanickingBindingObserverStopsNobody(t *testing.T) {
	t.Parallel()
	b := mustNew(core.NewBinding(core.BindingConfig{Version: versiontest.Profile()}))
	b.OnChange(func(context.Context, datatype.FabricIndex, []bindingdef.TargetStruct, []bindingdef.TargetStruct) {
		panic("observer")
	})
	var r changeRecorder
	b.OnChange(r.fn)
	entry := bindingdef.TargetStruct{Group: new(datatype.GroupID(1)), FabricIndex: 1}
	if _, err := b.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0, []bindingdef.TargetStruct{entry}); err != nil {
		t.Fatal(err)
	}
	if got := r.take(); len(got) != 1 || coreEntries(b) == nil {
		t.Errorf("told %+v, entries %+v; want one change", got, coreEntries(b))
	}
}

// TestAReorderedBindingListIsAChange: the attribute's value is the list in its
// order, so a list with the same entries in another order is told to the attribute
// listeners; the entries are the same, so an OnChange observer has nothing to do
// and hears nothing.
func TestAReorderedBindingListIsAChange(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	e1 := bindingdef.TargetStruct{Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1))}
	e2 := bindingdef.TargetStruct{Node: new(datatype.NodeID(3)), Endpoint: new(datatype.EndpointNumber(1))}
	if _, err := b.MatterWrite(fabricCtx(1), 0, []bindingdef.TargetStruct{e1, e2}); err != nil {
		t.Fatal(err)
	}
	var observers changeRecorder
	b.OnChange(observers.fn)
	var told []contract.Change
	b.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c) })
	if _, err := b.MatterWrite(fabricCtx(1), 0, []bindingdef.TargetStruct{e2, e1}); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 {
		t.Fatalf("told %d changes, want 1", len(told))
	}
	if v, ok := told[0].Value(bindingdef.AttrBinding); !ok || core.BindingKey(v.([]bindingdef.TargetStruct)[0]) != "1/3//1/" {
		t.Errorf("the change states %v, want the list in its new order", v)
	}
	if got := observers.take(); len(got) != 0 {
		t.Errorf("the OnChange observers heard %+v of the same entries", got)
	}
}
