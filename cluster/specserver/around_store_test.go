// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// storeCall is one run of an AroundStore reaction.
type storeCall struct {
	origin contract.Origin
	ids    []datatype.AttributeID
}

// aroundStorePaths is every exported method of *specserver.Server and
// *specserver.Tx that stores an attribute value, keyed "Server.<name>" or
// "Tx.<name>": each stores Condition 41 (LastChangedTime 1000 for the
// controller's write) and reports the origin it stores with.
var aroundStorePaths = map[string]struct {
	origin contract.Origin
	attr   datatype.AttributeID
	store  func(srv *specserver.Server) error
}{
	"Server.Set": {contract.OriginHostSet, hepa.AttrCondition, func(srv *specserver.Server) error {
		return srv.Set(hepa.AttrCondition, uint8(41))
	}},
	"Server.SetAttributes": {contract.OriginHostSet, hepa.AttrCondition, func(srv *specserver.Server) error {
		return srv.SetAttributes(hepa.Patch{Condition: new(uint8(41))})
	}},
	"Server.SetAttributesFrom": {contract.OriginCommand, hepa.AttrCondition, func(srv *specserver.Server) error {
		return srv.SetAttributesFrom(contract.OriginCommand, hepa.Patch{Condition: new(uint8(41))})
	}},
	"Server.SetAttributesKept": {contract.OriginHostSet, hepa.AttrCondition, func(srv *specserver.Server) error {
		return srv.SetAttributesKept(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}, func() {})
	}},
	"Server.MatterWrite": {contract.OriginControllerWrite, hepa.AttrLastChangedTime, func(srv *specserver.Server) error {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime, uint32(1000))
		return err
	}},
	"Tx.SetAttributes": {contract.OriginHostSet, hepa.AttrCondition, func(srv *specserver.Server) error {
		tx := srv.Begin()
		defer tx.Commit()
		return tx.SetAttributes(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))})
	}},
	"Tx.SetAttributesKept": {contract.OriginHostSet, hepa.AttrCondition, func(srv *specserver.Server) error {
		tx := srv.Begin()
		defer tx.Commit()
		return tx.SetAttributesKept(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}, func() {})
	}},
}

// aroundStoreNotStoring are the exported methods of *specserver.Server and
// *specserver.Tx that store no attribute value themselves: reads, checks,
// registrations, the lifecycle, a change mark without a value, Begin
// (its Tx's methods are classified on their own) and MatterInvoke (a
// handler stores through a Set, which is classified).
var aroundStoreNotStoring = []string{
	"Server.Accepts", "Server.Begin", "Server.CheckConformance", "Server.CheckRequest", "Server.CheckSet",
	"Server.CheckValue", "Server.Context", "Server.Definition", "Server.EmitEvent", "Server.Emits",
	"Server.EnumSupported", "Server.EventPriority", "Server.FeatureMap", "Server.Handle", "Server.Handles",
	"Server.HasFeature", "Server.IsTimed", "Server.MarkChanged", "Server.MarkQuietChanged", "Server.MatterClose",
	"Server.MatterDataVersion", "Server.MatterDescribe", "Server.MatterInvoke", "Server.MatterRead",
	"Server.MatterStart", "Server.OnAttributeChange", "Server.OnAttributeReport", "Server.PatchDefaults",
	"Server.ReadGlobal", "Server.Revision", "Server.Serves", "Server.SetBeforeWrite", "Server.SetEndpoint",
	"Server.SetMatterEventEmitter", "Server.UnimplementedMandatoryCommands", "Server.ValidateWrite", "Server.Value",
	"Tx.Commit", "Tx.MarkChanged", "Tx.MarkQuietChanged",
}

// TestAroundStoreRunsOnEveryStorePath (A78): every exported method of
// *Server and *Tx is classified — a new one fails here until it is — and
// every storing one runs the server's AroundStore once, with its origin
// and the attribute it stores, around the store: the value is stored
// inside the reaction's store call, not before it.
func TestAroundStoreRunsOnEveryStorePath(t *testing.T) {
	t.Parallel()
	for _, typ := range []reflect.Type{reflect.TypeFor[*specserver.Server](), reflect.TypeFor[*specserver.Tx]()} {
		for i := range typ.NumMethod() {
			name := typ.Elem().Name() + "." + typ.Method(i).Name
			if _, ok := aroundStorePaths[name]; !ok && !slices.Contains(aroundStoreNotStoring, name) {
				t.Errorf("%s is not classified: does it store an attribute value, and through AroundStore?", name)
			}
		}
	}
	for name, path := range aroundStorePaths {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var srv *specserver.Server
			var calls []storeCall
			srv = hepaServer(t, specserver.Config{AroundStore: func(_ context.Context, origin contract.Origin, values map[datatype.AttributeID]any, store func() error) error {
				ids := make([]datatype.AttributeID, 0, len(values))
				for id := range values {
					ids = append(ids, id)
				}
				calls = append(calls, storeCall{origin, ids})
				before, _ := srv.Value(path.attr)
				err := store()
				if after, _ := srv.Value(path.attr); reflect.DeepEqual(after, before) {
					t.Errorf("%v not stored inside the reaction's store call", path.attr)
				}
				return err
			}})
			if err := path.store(srv); err != nil {
				t.Fatal(err)
			}
			want := []storeCall{{path.origin, []datatype.AttributeID{path.attr}}}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("reaction calls %+v, want %+v", calls, want)
			}
		})
	}
}

// TestAroundStoreRefuses: a reaction that returns without calling store
// stores nothing and its error is the call's; a second call of store
// stores nothing more and errs.
func TestAroundStoreRefuses(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused")
	srv := hepaServer(t, specserver.Config{AroundStore: func(_ context.Context, _ contract.Origin, values map[datatype.AttributeID]any, store func() error) error {
		if values[hepa.AttrCondition] == uint8(42) {
			return refused
		}
		if err := store(); err != nil {
			return err
		}
		if err := store(); err == nil {
			t.Error("a second store call succeeded")
		}
		return nil
	}})
	told := 0
	srv.OnAttributeChange(func(contract.Change) { told++ })
	if err := srv.Set(hepa.AttrCondition, uint8(42)); !errors.Is(err, refused) {
		t.Fatalf("Set = %v, want the reaction's refusal", err)
	}
	if v, _ := srv.Value(hepa.AttrCondition); v != uint8(40) || told != 0 {
		t.Fatalf("after a refusal: Condition %v, told %d; want 40 and none", v, told)
	}
	if err := srv.Set(hepa.AttrCondition, uint8(41)); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.Value(hepa.AttrCondition); v != uint8(41) || told != 1 {
		t.Fatalf("Condition %v, told %d; want 41, once", v, told)
	}
}
