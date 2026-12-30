// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/spec"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestASetParkedAfterItsStoreKeepsItsPlace: a Set held up between its store and
// the telling is told ahead of the one stored after it, although the later one
// reaches the telling first.
func TestASetParkedAfterItsStoreKeepsItsPlace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv := hepaServer(t, specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrCondition: uint8(80)}})
		var (
			told    []string
			parked  = make(chan struct{})
			first   atomic.Bool
			version = srv.MatterDataVersion()
		)
		specserver.SetWindowHooksForTests(srv, func() {
			if first.CompareAndSwap(false, true) {
				<-parked
			}
		}, nil)
		srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
			for _, v := range c.Values {
				told = append(told, fmt.Sprintf("%v>%v", v.Old, v.New))
			}
		})
		set := func(v uint8) {
			if err := srv.Set(t.Context(), hepa.AttrCondition, v); err != nil {
				t.Error(err)
			}
		}
		go set(70)
		synctest.Wait()
		set(60)
		close(parked)
		synctest.Wait()
		if want := []string{"80>70", "70>60"}; !slices.Equal(told, want) {
			t.Errorf("told %q, want %q", told, want)
		}
		if d := srv.MatterDataVersion() - version; d != 2 {
			t.Errorf("two stores advanced the version %d times", d)
		}
	})
}

// TestTheVersionIsNeverBehindTheValue: a listener that reads the data version and
// then the value, as a report does, holds no value under the version it was
// stored after: two reads of one version have one value.
func TestTheVersionIsNeverBehindTheValue(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrLastChangedTime: uint32(0)}})
	var (
		mu   sync.Mutex
		seen = map[datatype.DataVersion]map[any]bool{}
	)
	srv.OnAttributeChange(func(context.Context, contract.Change) {
		// A value whose version is the same before and after its read belongs
		// to that version.
		v0 := srv.MatterDataVersion()
		value, _ := srv.Value(hepa.AttrLastChangedTime)
		if srv.MatterDataVersion() != v0 {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if seen[v0] == nil {
			seen[v0] = map[any]bool{}
		}
		seen[v0][value] = true
	})
	var wg sync.WaitGroup
	for g := range uint32(2) {
		wg.Go(func() {
			for i := range uint32(2000) {
				if err := srv.Set(context.Background(), hepa.AttrLastChangedTime, 1+g+2*i); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if len(seen) == 0 {
		t.Fatal("no version was read around a value: nothing was measured")
	}
	for v, values := range seen {
		if len(values) != 1 {
			t.Errorf("version %d was read with the values %v", v, values)
		}
	}
}

// TestAListIsTheServersFromItsStore: a host that goes on using the list it
// handed over changes neither what the server holds nor what the change states.
func TestAListIsTheServersFromItsStore(t *testing.T) {
	t.Parallel()
	list := func(name string) spec.List[hepa.ReplacementProductStruct] {
		return spec.List[hepa.ReplacementProductStruct]{{ProductIdentifierType: hepa.ProductIdentifierTypeUpc, ProductIdentifierValue: name}}
	}
	initial, set := list("initial"), list("set")
	srv, err := specserver.New(hepa.Definition(versiontest.Profile()),
		specserver.Selection{Features: uint32(hepa.FeatureReplacementProductList)},
		specserver.Config{Unimplemented: true, Initial: map[datatype.AttributeID]any{hepa.AttrReplacementProductList: initial}})
	if err != nil {
		t.Fatal(err)
	}
	told := tell(srv)
	initial[0].ProductIdentifierValue = "changed by the host"
	if got, _ := srv.Value(hepa.AttrReplacementProductList); !reflect.DeepEqual(got, list("initial")) {
		t.Errorf("the initial list reads %v after the host changed its own", got)
	}
	if err := srv.Set(t.Context(), hepa.AttrReplacementProductList, set); err != nil {
		t.Fatal(err)
	}
	set[0].ProductIdentifierValue = "changed by the host"
	if got, _ := srv.Value(hepa.AttrReplacementProductList); !reflect.DeepEqual(got, list("set")) {
		t.Errorf("the list set reads %v after the host changed its own", got)
	}
	if want := from(hepa.AttrReplacementProductList, list("initial"), list("set")); len(*told) != 1 || !reflect.DeepEqual((*told)[0].Values, []contract.AttributeValue{want}) {
		t.Errorf("the change does not state the list as it was set")
	}
}
