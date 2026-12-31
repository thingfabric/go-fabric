// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/spec/powersource"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// tell records what srv tells its change listeners.
func tell(srv contract.AttributeChangeNotifier) *[]contract.Change {
	told := &[]contract.Change{}
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { *told = append(*told, c) })
	return told
}

// from is the entry of an attribute that changed from old to now.
func from(id datatype.AttributeID, old, now any) contract.AttributeValue {
	return contract.AttributeValue{ID: id, New: now, Old: old, HasOld: true}
}

// TestChangeStatesTheCommittedValuesParityMatterJS: a change listener is
// handed the value the change stored and the one it replaced, captured with
// the store (packages/node/src/behavior/state/managed/Datasource.ts:1692-1711
// at 2fc8945be #noteIfChanged), whoever made it: a
// host's Set, a controller's write, a Set of several attributes.
func TestChangeStatesTheCommittedValuesParityMatterJS(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrCondition: uint8(80)}})
	told := tell(srv)
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	if err := srv.Set(ctx, hepa.AttrCondition, uint8(70)); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, hepa.AttrLastChangedTime, uint64(9)); err != nil {
		t.Fatal(err)
	}
	both := hepaPatch{Condition: new(uint8(60)), Null: []datatype.AttributeID{hepa.AttrLastChangedTime}}
	if err := srv.SetAttributes(ctx, both); err != nil {
		t.Fatal(err)
	}
	if err := srv.MarkChanged(ctx, hepa.AttrChangeIndication); err != nil {
		t.Fatal(err)
	}
	want := []contract.Change{
		{Attributes: []datatype.AttributeID{hepa.AttrCondition}, Origin: contract.OriginHostSet, Values: []contract.AttributeValue{from(hepa.AttrCondition, uint8(80), uint8(70))}},
		{Attributes: []datatype.AttributeID{hepa.AttrLastChangedTime}, Origin: contract.OriginControllerWrite, Values: []contract.AttributeValue{from(hepa.AttrLastChangedTime, nil, uint32(9))}},
		{Attributes: []datatype.AttributeID{hepa.AttrCondition, hepa.AttrLastChangedTime}, Origin: contract.OriginHostSet, Values: []contract.AttributeValue{
			from(hepa.AttrCondition, uint8(70), uint8(60)), from(hepa.AttrLastChangedTime, uint32(9), nil),
		}},
		// Reported, not stored: markChanged (internal/ServerBehaviorBacking.ts:178-210) emits no value.
		{Attributes: []datatype.AttributeID{hepa.AttrChangeIndication}, Origin: contract.OriginHostSet},
	}
	if !reflect.DeepEqual(*told, want) {
		t.Errorf("told %s\nwant %s", paritytest.Show(*told...), paritytest.Show(want...))
	}
}

// TestOneSetIsOneValuePairParityMatterJS: several stores of an attribute in
// one host set are one change, from the value before the set to the last one
// stored (Datasource.ts:1662-1670 #computeStoredChanges, :1693-1695
// #noteIfChanged, at 2fc8945be). A set that ends where it began is told with
// equal values, where matter.js tells nobody (:1695-1697 #noteIfChanged): each
// store here is readable before the set commits.
func TestOneSetIsOneValuePairParityMatterJS(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrCondition: uint8(80)}})
	told := tell(srv)
	set := func(values ...uint8) {
		t.Helper()
		tx := srv.Begin(t.Context())
		for _, v := range values {
			if err := tx.SetAttributes(contract.OriginHostSet, hepaPatch{Condition: &v}); err != nil {
				t.Fatal(err)
			}
		}
		tx.Commit()
	}
	v0 := srv.MatterDataVersion()
	set(70, 60, 50)
	set(40, 50)
	want := []contract.Change{{Values: []contract.AttributeValue{from(hepa.AttrCondition, uint8(80), uint8(50))}}, {Values: []contract.AttributeValue{from(hepa.AttrCondition, uint8(50), uint8(50))}}}
	if len(*told) != 2 || !reflect.DeepEqual((*told)[0].Values, want[0].Values) || !reflect.DeepEqual((*told)[1].Values, want[1].Values) {
		t.Errorf("told %s, want the values %s", paritytest.Show(*told...), paritytest.Show(want...))
	}
	if d := srv.MatterDataVersion() - v0; d != 2 {
		t.Errorf("version +%d for two sets, want +2", d)
	}
}

// TestQuieterChangesStateEachValueParityMatterJS: the change listeners get
// every change of a quieter attribute at once with its values, as an observer
// of the event itself does (QuietEvent, packages/node/src/behavior/Events.ts:274-296
// at 2fc8945be), and the reports none: the wire is told of names
// (#configureEventSuppression, internal/ServerBehaviorBacking.ts:227-266).
func TestQuieterChangesStateEachValueParityMatterJS(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	const id = powersource.AttrBatPercentRemaining
	srv, err := specserver.New(powersource.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(powersource.FeatureBattery), Attributes: []datatype.AttributeID{id}},
		specserver.Config{Clock: clk, Initial: map[datatype.AttributeID]any{id: uint8(200)}})
	if err != nil {
		t.Fatal(err)
	}
	told := tell(srv)
	var reports []contract.Change
	srv.OnAttributeReport(func(_ context.Context, c contract.Change) { reports = append(reports, c) })
	for _, v := range []uint8{198, 196, 194} {
		if err := srv.Set(t.Context(), id, v); err != nil {
			t.Fatal(err)
		}
	}
	clk.Advance(time.Minute)
	var pairs []contract.AttributeValue
	for _, c := range *told {
		pairs = append(pairs, c.Values...)
	}
	if want := []contract.AttributeValue{from(id, uint8(200), uint8(198)), from(id, uint8(198), uint8(196)), from(id, uint8(196), uint8(194))}; !reflect.DeepEqual(pairs, want) {
		t.Errorf("told %s, want %s", paritytest.Show(contract.Change{Values: pairs}), paritytest.Show(contract.Change{Values: want}))
	}
	if len(reports) != 2 || slices.ContainsFunc(reports, func(c contract.Change) bool { return c.Values != nil }) {
		t.Errorf("reported %s, want two reports without values", paritytest.Show(reports...))
	}
	if err := srv.MarkQuietChanged(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if last := (*told)[len(*told)-1]; !slices.Equal(last.Attributes, []datatype.AttributeID{id}) || last.Values != nil {
		t.Errorf("a marked change told %s, want the id alone", paritytest.Show(last))
	}
}

// TestChangeOfASourceStatesNoOldValue: with a Source the stored value need
// not be the one the attribute had, so a change states the new one alone.
func TestChangeOfASourceStatesNoOldValue(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{Source: silentSource{}, Initial: map[datatype.AttributeID]any{hepa.AttrLastChangedTime: uint32(5)}})
	told := tell(srv)
	if _, err := srv.MatterWrite(contract.WithSubject(t.Context(), contract.InternalSubject()), hepa.AttrLastChangedTime, uint64(9)); err != nil {
		t.Fatal(err)
	}
	if want := []contract.AttributeValue{{ID: hepa.AttrLastChangedTime, New: uint32(9)}}; len(*told) != 1 || !reflect.DeepEqual((*told)[0].Values, want) {
		t.Errorf("told %s, want the values %s", paritytest.Show(*told...), paritytest.Show(contract.Change{Values: want}))
	}
}

// silentSource is a Source that answers nothing.
type silentSource struct{}

func (silentSource) MatterAttribute(context.Context, datatype.AttributeID) (any, bool) {
	return nil, false
}

// TestConcurrentChangesStateTheirOwnValue: of two goroutines that store
// different values each change states the one its store made, never what the
// other stored by the time the listener runs: the values told are the values
// stored, each as often, and so are the ones replaced.
func TestConcurrentChangesStateTheirOwnValue(t *testing.T) {
	t.Parallel()
	const each = 200
	srv := hepaServer(t, specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrCondition: uint8(0), hepa.AttrLastChangedTime: uint32(0)}})
	var (
		mu       sync.Mutex
		now, old = map[uint32]int{}, map[uint32]int{}
	)
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		n, _ := c.Value(hepa.AttrLastChangedTime)
		o, _ := c.Old(hepa.AttrLastChangedTime)
		mu.Lock()
		defer mu.Unlock()
		now[n.(uint32)]++ //nolint:forcetypeassert // the stored form
		old[o.(uint32)]++ //nolint:forcetypeassert // the stored form
	})
	var wg sync.WaitGroup
	for g := range uint32(2) {
		wg.Go(func() {
			for i := range uint32(each) {
				if err := srv.Set(context.Background(), hepa.AttrLastChangedTime, 1+g+2*i); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	last, _ := srv.Value(hepa.AttrLastChangedTime)
	for v := uint32(1); v <= 2*each; v++ {
		wantOld := 1
		if v == last {
			wantOld = 0
		}
		if now[v] != 1 || old[v] != wantOld {
			t.Errorf("%d told as the new value %d times and as the old one %d times, want 1 and %d", v, now[v], old[v], wantOld)
		}
	}
	if old[0] != 1 {
		t.Errorf("the first value told as the old one %d times, want 1", old[0])
	}
}

// TestStatedListIsNotChangedByTheNextStore: a list a listener keeps from a
// change stays what the change stored.
func TestStatedListIsNotChangedByTheNextStore(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(hepa.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(hepa.FeatureReplacementProductList)}, specserver.Config{Unimplemented: true})
	if err != nil {
		t.Fatal(err)
	}
	told := tell(srv)
	product := func(name string) hepa.ReplacementProductStruct {
		return hepa.ReplacementProductStruct{ProductIdentifierType: hepa.ProductIdentifierTypeUpc, ProductIdentifierValue: name}
	}
	for _, l := range [][]hepa.ReplacementProductStruct{{product("a"), product("b")}, {product("c")}} {
		if err := srv.SetAttributes(t.Context(), hepaPatch{ReplacementProductList: &l}); err != nil {
			t.Fatal(err)
		}
	}
	want := spec.List[hepa.ReplacementProductStruct]{product("a"), product("b")}
	first, _ := (*told)[0].Value(hepa.AttrReplacementProductList)
	replaced, _ := (*told)[1].Old(hepa.AttrReplacementProductList)
	if !reflect.DeepEqual(first, want) || !reflect.DeepEqual(replaced, want) {
		t.Errorf("the first change's list reads %v, the second's old one %v; want %v", first, replaced, want)
	}
}

// TestTypedStateIsTheChanges: a typed listener's state has the values the
// change states, whatever was stored before the listener ran, and reads the
// others then; the queued form keeps the state of the report.
func TestTypedStateIsTheChanges(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrCondition: uint8(80)}})
	// The first listener stores another change before the next one hears of
	// the one it was told.
	overtaken := false
	srv.OnAttributeChange(func(ctx context.Context, _ contract.Change) {
		if overtaken {
			return
		}
		overtaken = true
		if err := srv.SetAttributes(ctx, hepaPatch{Condition: new(uint8(10)), LastChangedTime: new(uint32(7)), ChangeIndication: new(hepa.ChangeIndicationCritical)}); err != nil {
			t.Error(err)
		}
	})
	var inline, queued []hepaState
	specserver.OnChanged(srv, func(_ context.Context, s hepaState, _ contract.Change) { inline = append(inline, s) })
	q := &inlineQueue{}
	typed, err := wrapseam.Of[hepa.Server](srv, q)
	if err != nil {
		t.Fatal(err)
	}
	specserver.OnChangedAsync(typed.Wrapper, func(_ context.Context, s hepaState, _ contract.Change) { queued = append(queued, s) })
	if err := srv.SetAttributes(t.Context(), hepaPatch{Condition: new(uint8(70)), LastChangedTime: new(uint32(6))}); err != nil {
		t.Fatal(err)
	}
	if err := srv.Set(t.Context(), hepa.AttrCondition, uint8(9)); err != nil {
		t.Fatal(err)
	}
	q.drain()
	for name, got := range map[string][]hepaState{"inline": inline, "queued": queued} {
		if len(got) != 3 {
			t.Fatalf("%s: %d states, want 3", name, len(got))
		}
		// The change made from inside a listener is told after the one it was
		// told, whose state has that one's values although they are replaced.
		for i, want := range []struct {
			condition uint8
			at        uint32
		}{{70, 6}, {10, 7}, {9, 7}} {
			if s := got[i]; s.Condition != want.condition || s.LastChangedTime == nil || *s.LastChangedTime != want.at || s.ChangeIndication != hepa.ChangeIndicationCritical {
				t.Errorf("%s: state %d is %+v, want Condition %d, LastChangedTime %d and ChangeIndication as read", name, i, s, want.condition, want.at)
			}
		}
	}
}
