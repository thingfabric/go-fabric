// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
	path   specserver.StorePath
	origin contract.Origin
	ids    []datatype.AttributeID
	// kept is the stored value the reaction's keep step read.
	kept any
}

// aroundStorePaths is every exported method of *specserver.Server and
// *specserver.Tx that stores an attribute value, keyed "Server.<name>" or
// "Tx.<name>": each stores Condition 41 (LastChangedTime 1000 for the
// controller's write) and reports the origin it stores with.
var aroundStorePaths = map[string]struct {
	path   specserver.StorePath
	origin contract.Origin
	attr   datatype.AttributeID
	store  func(srv *specserver.Server) error
}{
	"Server.Set": {specserver.StoreSet, contract.OriginHostSet, hepa.AttrCondition, func(srv *specserver.Server) error {
		return srv.Set(context.Background(), hepa.AttrCondition, uint8(41))
	}},
	"Server.SetAttributes": {specserver.StoreSet, contract.OriginHostSet, hepa.AttrCondition, func(srv *specserver.Server) error {
		return srv.SetAttributes(context.Background(), hepa.Patch{Condition: new(uint8(41))})
	}},
	"Server.SetAttributesFrom": {specserver.StoreSet, contract.OriginCommand, hepa.AttrCondition, func(srv *specserver.Server) error {
		return srv.SetAttributesFrom(context.Background(), contract.OriginCommand, hepa.Patch{Condition: new(uint8(41))})
	}},
	"Server.SetAttributesKept": {specserver.StoreSet, contract.OriginHostSet, hepa.AttrCondition, func(srv *specserver.Server) error {
		return srv.SetAttributesKept(context.Background(), contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}, func() {})
	}},
	"Server.MatterWrite": {specserver.StoreWrite, contract.OriginControllerWrite, hepa.AttrLastChangedTime, func(srv *specserver.Server) error {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime, uint32(1000))
		return err
	}},
	"Tx.Write": {specserver.StoreWrite, contract.OriginControllerWrite, hepa.AttrLastChangedTime, func(srv *specserver.Server) error {
		tx := srv.Begin(context.Background())
		defer tx.Commit()
		_, err := tx.Write(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime, uint32(1000))
		return err
	}},
	"Tx.SetAttributes": {specserver.StoreTx, contract.OriginHostSet, hepa.AttrCondition, func(srv *specserver.Server) error {
		tx := srv.Begin(context.Background())
		defer tx.Commit()
		return tx.SetAttributes(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))})
	}},
	"Tx.SetAttributesKept": {specserver.StoreTx, contract.OriginHostSet, hepa.AttrCondition, func(srv *specserver.Server) error {
		tx := srv.Begin(context.Background())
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
// every storing one runs the server's AroundStore once, with its path, its
// origin and the attribute it stores, around the store: the value is
// stored inside the reaction's store call, not before it, and the
// reaction's keep step reads it stored (review PR 2, C-1, C-3).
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
			srv = hepaServer(t, specserver.Config{AroundStore: func(_ context.Context, call specserver.StoreCall, store func(keep func(specserver.Siblings)) error) error {
				ids := make([]datatype.AttributeID, 0, len(call.Values))
				for id := range call.Values {
					ids = append(ids, id)
				}
				calls = append(calls, storeCall{path: call.Path, origin: call.Origin, ids: ids})
				before, _ := srv.Value(path.attr)
				err := store(func(stored specserver.Siblings) {
					calls[len(calls)-1].kept, _ = stored(path.attr)
				})
				if after, _ := srv.Value(path.attr); reflect.DeepEqual(after, before) {
					t.Errorf("%v not stored inside the reaction's store call", path.attr)
				}
				return err
			}})
			if err := path.store(srv); err != nil {
				t.Fatal(err)
			}
			stored, _ := srv.Value(path.attr)
			want := []storeCall{{path.path, path.origin, []datatype.AttributeID{path.attr}, stored}}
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
	srv := hepaServer(t, specserver.Config{AroundStore: func(_ context.Context, call specserver.StoreCall, store func(func(specserver.Siblings)) error) error {
		if call.Values[hepa.AttrCondition] == uint8(42) {
			return refused
		}
		if err := store(nil); err != nil {
			return err
		}
		if err := store(nil); err == nil {
			t.Error("a second store call succeeded")
		}
		return nil
	}})
	told := 0
	srv.OnAttributeChange(func(context.Context, contract.Change) { told++ })
	if err := srv.Set(context.Background(), hepa.AttrCondition, uint8(42)); !errors.Is(err, refused) {
		t.Fatalf("Set = %v, want the reaction's refusal", err)
	}
	if v, _ := srv.Value(hepa.AttrCondition); v != uint8(40) || told != 0 {
		t.Fatalf("after a refusal: Condition %v, told %d; want 40 and none", v, told)
	}
	if err := srv.Set(context.Background(), hepa.AttrCondition, uint8(41)); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.Value(hepa.AttrCondition); v != uint8(41) || told != 1 {
		t.Fatalf("Condition %v, told %d; want 41, once", v, told)
	}
}

// TestAroundStoreCannotReportUnstored (review PR 2, C-2): a reaction that
// returns nil without calling store refuses the call — a Set errs, a
// controller's write is answered with an error — and one that swallows
// store's error returns it all the same; nothing is stored either way.
func TestAroundStoreCannotReportUnstored(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	t.Run("not called", func(t *testing.T) {
		t.Parallel()
		srv := hepaServer(t, specserver.Config{AroundStore: func(context.Context, specserver.StoreCall, func(func(specserver.Siblings)) error) error {
			return nil
		}})
		if err := srv.Set(context.Background(), hepa.AttrCondition, uint8(41)); !errors.Is(err, specserver.ErrNotStored) {
			t.Errorf("Set = %v although the reaction did not store, want ErrNotStored", err)
		}
		if changed, err := srv.MatterWrite(ctx, hepa.AttrLastChangedTime, uint32(1000)); !errors.Is(err, specserver.ErrNotStored) {
			t.Errorf("MatterWrite = %v, %v although the reaction did not store, want ErrNotStored", changed, err)
		}
		if v, _ := srv.Value(hepa.AttrCondition); v != uint8(40) {
			t.Errorf("Condition %v, want 40", v)
		}
	})
	t.Run("error swallowed", func(t *testing.T) {
		t.Parallel()
		srv := hepaServer(t, specserver.Config{AroundStore: func(_ context.Context, _ specserver.StoreCall, store func(func(specserver.Siblings)) error) error {
			_ = store(nil)
			return nil
		}})
		if err := srv.Set(context.Background(), hepa.AttrCondition, uint8(101)); !errors.Is(err, specserver.ErrInvalidValue) {
			t.Errorf("Set of an out-of-range value = %v, want store's ErrInvalidValue", err)
		}
		if v, _ := srv.Value(hepa.AttrCondition); v != uint8(40) {
			t.Errorf("Condition %v, want 40", v)
		}
	})
	t.Run("reaction's own error joins store's", func(t *testing.T) {
		t.Parallel()
		own := errors.New("own")
		srv := hepaServer(t, specserver.Config{AroundStore: func(_ context.Context, _ specserver.StoreCall, store func(func(specserver.Siblings)) error) error {
			_ = store(nil)
			return own
		}})
		err := srv.Set(context.Background(), hepa.AttrCondition, uint8(101))
		if !errors.Is(err, own) || !errors.Is(err, specserver.ErrInvalidValue) {
			t.Errorf("Set = %v, want the reaction's error and store's", err)
		}
	})
}

// TestAroundStoreKeepOrder: the reaction's keep step runs in the hold that
// stores, after a SetAttributesKept call's own keep and before any change
// listener is told; a refused store runs neither.
func TestAroundStoreKeepOrder(t *testing.T) {
	t.Parallel()
	var order []string
	srv := hepaServer(t, specserver.Config{AroundStore: func(_ context.Context, _ specserver.StoreCall, store func(func(specserver.Siblings)) error) error {
		return store(func(specserver.Siblings) { order = append(order, "reaction") })
	}})
	srv.OnAttributeChange(func(context.Context, contract.Change) { order = append(order, "told") })
	if err := srv.SetAttributesKept(context.Background(), contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}, func() { order = append(order, "keep") }); err != nil {
		t.Fatal(err)
	}
	if want := []string{"keep", "reaction", "told"}; !slices.Equal(order, want) {
		t.Fatalf("order %v, want %v", order, want)
	}
	order = nil
	if err := srv.SetAttributesKept(context.Background(), contract.OriginHostSet, hepa.Patch{Condition: new(uint8(101))}, func() { order = append(order, "keep") }); err == nil {
		t.Fatal("an out-of-range Set succeeded")
	}
	if len(order) != 0 {
		t.Fatalf("a refused store ran %v", order)
	}
}
