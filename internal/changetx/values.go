// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetx

import (
	"cmp"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/moved"
)

// Values are what one act changed, an entry for each attribute: the values
// it was changed from and to, or only that it changed. The zero value is
// empty and ready.
//
// An attribute added twice is one change of the act: from what the first one
// replaced to what the last one stored, as matter.js compares the committed
// value with the one before the transaction
// (packages/node/src/behavior/state/managed/Datasource.ts:1692-1711
// #noteIfChanged at 2fc8945be). A step that states no value leaves a gap no other step closes:
// after it, the value the attribute has is unknown, and so is the one a later
// step replaced. An attribute that ends with the value it had stays in the
// list, because a reader may have seen the value between.
type Values struct{ entries []entry }

// entry is one attribute's change; without stated, value has the id alone.
type entry struct {
	value  contract.AttributeValue
	stated bool
}

// Add adds changes with their values, then changes without, in that order.
func (l *Values) Add(values []contract.AttributeValue, unstated []datatype.AttributeID) {
	for _, v := range values {
		if e := l.of(v.ID); e == nil {
			l.entries = append(l.entries, entry{v, true})
		} else if e.stated {
			e.value.New = v.New
		} else {
			e.value.New, e.stated = v.New, true
		}
	}
	for _, id := range unstated {
		if e := l.of(id); e == nil {
			l.entries = append(l.entries, entry{value: contract.AttributeValue{ID: id}})
		} else {
			*e = entry{value: contract.AttributeValue{ID: id}}
		}
	}
}

func (l *Values) of(id datatype.AttributeID) *entry {
	for i := range l.entries {
		if l.entries[i].value.ID == id {
			return &l.entries[i]
		}
	}
	return nil
}

// Lists returns the entries that have values and the ids of the others, each
// ascending.
func (l *Values) Lists() (values []contract.AttributeValue, unstated []datatype.AttributeID) {
	for _, e := range l.entries {
		if e.stated {
			values = append(values, e.value)
		} else {
			unstated = append(unstated, e.value.ID)
		}
	}
	slices.SortFunc(values, byID)
	slices.Sort(unstated)
	return values, unstated
}

// Change is the [contract.Change] of an act that changed values and unstated:
// every attribute once, ascending. It may keep values, which the caller does
// not change afterwards.
func Change(origin contract.Origin, values []contract.AttributeValue, unstated []datatype.AttributeID) contract.Change {
	if len(unstated) > 0 || !ascending(values) {
		var l Values
		l.Add(values, unstated)
		values, unstated = l.Lists()
	}
	ids := make([]datatype.AttributeID, 0, len(values)+len(unstated))
	for i := range values {
		ids = append(ids, values[i].ID)
	}
	if len(unstated) > 0 {
		ids = append(ids, unstated...)
		slices.Sort(ids)
	}
	return contract.Change{Attributes: ids, Origin: origin, Values: values}
}

// Snapshot are the values value answers for ids, in their order: what a server
// takes before a store, in the hold of it, for [Changed] to compare with. ids
// are attributes stored under the lock of that hold, and value is the function
// a read answers them with.
func Snapshot(ids []datatype.AttributeID, value func(datatype.AttributeID) any) []contract.AttributeValue {
	values := make([]contract.AttributeValue, len(ids))
	for i, id := range ids {
		values[i] = contract.AttributeValue{ID: id, New: value(id)}
	}
	return values
}

// Changed are the attributes of before, a [Snapshot], whose value is another
// one now, from the value before to the present one. The caller has held the
// lock since it took before. Values are compared by what they hold
// ([moved.Equal]), so a list, an octet string or a pointer made anew on each read
// is no change by itself, nor is an empty list for a nil one of its type; one the
// server edits in place is, only if value answers a copy.
func Changed(before []contract.AttributeValue, value func(datatype.AttributeID) any) []contract.AttributeValue {
	var changed []contract.AttributeValue
	for _, b := range before {
		if v := value(b.ID); !moved.Equal(v, b.New) {
			changed = append(changed, contract.AttributeValue{ID: b.ID, New: v, Old: b.New, HasOld: true})
		}
	}
	return changed
}

// ascending reports whether values are in the order of their ids, each once.
func ascending(values []contract.AttributeValue) bool {
	for i := 1; i < len(values); i++ {
		if values[i-1].ID >= values[i].ID {
			return false
		}
	}
	return true
}

func byID(a, b contract.AttributeValue) int { return cmp.Compare(a.ID, b.ID) }
