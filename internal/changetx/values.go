// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package changetx

import (
	"cmp"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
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
