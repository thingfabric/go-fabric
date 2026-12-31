// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetx_test

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// step is one telling of an act: a value, or an attribute without one.
type step struct {
	values   []contract.AttributeValue
	unstated []datatype.AttributeID
}

func stated(id datatype.AttributeID, old, now any) step {
	return step{values: []contract.AttributeValue{{ID: id, New: now, Old: old, HasOld: true}}}
}

// TestCloseCoalescesValues: an attribute an act changed more than once is
// told once, from the first value replaced to the last one stored. A step
// without a value makes what follows it unknown as far as it is.
func TestCloseCoalescesValues(t *testing.T) {
	t.Parallel()
	unstated := step{unstated: []datatype.AttributeID{1}}
	for _, c := range []struct {
		name  string
		steps []step
		want  []contract.AttributeValue
	}{
		{"once", []step{stated(1, "A", "B")}, []contract.AttributeValue{{ID: 1, New: "B", Old: "A", HasOld: true}}},
		{"twice", []step{stated(1, "A", "B"), stated(1, "B", "C")}, []contract.AttributeValue{{ID: 1, New: "C", Old: "A", HasOld: true}}},
		{"and back", []step{stated(1, "A", "B"), stated(1, "B", "A")}, []contract.AttributeValue{{ID: 1, New: "A", Old: "A", HasOld: true}}},
		{"no value before", []step{{values: []contract.AttributeValue{{ID: 1, New: "B"}}}, stated(1, "B", "C")}, []contract.AttributeValue{{ID: 1, New: "C"}}},
		{"unstated", []step{unstated}, nil},
		{"unstated last", []step{stated(1, "A", "B"), unstated}, nil},
		{"unstated first", []step{unstated, stated(1, "B", "C")}, []contract.AttributeValue{{ID: 1, New: "C"}}},
		{"unstated between", []step{stated(1, "A", "B"), unstated, stated(1, "X", "C")}, []contract.AttributeValue{{ID: 1, New: "C"}}},
	} {
		var (
			l    cluster.AttributeChanges
			mu   sync.Mutex
			told []contract.Change
		)
		l.OnAttributeChange(func(_ context.Context, ch contract.Change) { told = append(told, ch) })
		l.OnAttributeReport(func(_ context.Context, ch contract.Change) {
			if ch.Values != nil {
				t.Errorf("%s: the report has values", c.name)
			}
		})
		tx := changetx.Begin(t.Context(), &l)
		for _, s := range c.steps {
			st := tx.Lock(&mu)
			st.NotifyValues(t.Context(), contract.OriginHostSet, s.values, s.unstated...)
			st.Unlock()
		}
		tx.Close()
		want := []contract.Change{{Attributes: []datatype.AttributeID{1}, Origin: contract.OriginHostSet, Values: c.want}}
		if !reflect.DeepEqual(told, want) {
			t.Errorf("%s: told %s, want %s", c.name, paritytest.Show(told...), paritytest.Show(want...))
		}
	}
}

// TestCloseStatesEachOrigin: the values of an attribute two origins changed
// are kept apart, as their changes are, and a quieter attribute's go to the
// change listeners alone.
func TestCloseStatesEachOrigin(t *testing.T) {
	t.Parallel()
	var (
		l             cluster.AttributeChanges
		mu            sync.Mutex
		told, reports []contract.Change
	)
	l.OnAttributeChange(func(_ context.Context, ch contract.Change) { told = append(told, ch) })
	l.OnAttributeReport(func(_ context.Context, ch contract.Change) { reports = append(reports, ch) })
	tx := changetx.Begin(t.Context(), &l)
	st := tx.Lock(&mu)
	st.NotifyValues(t.Context(), contract.OriginHostSet, stated(2, "A", "B").values, 9)
	st.ChangedValues(t.Context(), contract.OriginHostSet, stated(1, 5, 6).values)
	st.NotifyValues(t.Context(), contract.OriginCommand, stated(2, "B", "C").values)
	st.Unlock()
	tx.Close()
	if want := []contract.Change{
		{Attributes: []datatype.AttributeID{1, 2, 9}, Origin: contract.OriginHostSet, Values: []contract.AttributeValue{{ID: 1, New: 6, Old: 5, HasOld: true}, {ID: 2, New: "B", Old: "A", HasOld: true}}},
		{Attributes: []datatype.AttributeID{2}, Origin: contract.OriginCommand, Values: []contract.AttributeValue{{ID: 2, New: "C", Old: "B", HasOld: true}}},
	}; !reflect.DeepEqual(told, want) {
		t.Errorf("told %s, want %s", paritytest.Show(told...), paritytest.Show(want...))
	}
	if want := []contract.Change{
		{Attributes: []datatype.AttributeID{2, 9}, Origin: contract.OriginHostSet},
		{Attributes: []datatype.AttributeID{2}, Origin: contract.OriginCommand},
	}; !reflect.DeepEqual(reports, want) {
		t.Errorf("reported %s, want %s", paritytest.Show(reports...), paritytest.Show(want...))
	}
}

func TestChangedComparesWhatValuesHold(t *testing.T) {
	state := map[datatype.AttributeID]any{1: []uint8{1}, 2: uint16(5), 3: nil, 4: []uint8{7}}
	value := func(id datatype.AttributeID) any {
		if list, ok := state[id].([]uint8); ok {
			return slices.Clone(list)
		}
		return state[id]
	}
	before := changetx.Snapshot([]datatype.AttributeID{1, 2, 3, 4}, value)
	state[2], state[3] = uint16(6), uint16(1)
	state[4].([]uint8)[0] = 8
	want := []contract.AttributeValue{
		{ID: 2, New: uint16(6), Old: uint16(5), HasOld: true},
		{ID: 3, New: uint16(1), Old: nil, HasOld: true},
		{ID: 4, New: []uint8{8}, Old: []uint8{7}, HasOld: true},
	}
	if got := changetx.Changed(before, value); !reflect.DeepEqual(got, want) {
		t.Errorf("Changed = %#v, want %#v", got, want)
	}
}
