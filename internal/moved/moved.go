// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package moved tells which attributes of a cluster server a change moved:
// the server takes its [State] before and after, and reports and counts in
// its DataVersion what [State.Since] answers — nothing for a value that was
// set to what it was. matter.js does the same when a transaction commits
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673,
// :1692-1696 at effbe2151).
package moved

import (
	"reflect"

	"thingfabric.dev/go-fabric/datatype"
)

// Value is one attribute as a reader sees it. V is not written to once it is
// in a [State]: a server that changes a list in place gives a copy.
type Value struct {
	ID datatype.AttributeID
	V  any
}

// State is what a server holds at one moment, its attributes in the order
// they are to be reported in.
type State []Value

// Since is the attributes whose value differs from before, which has the same
// attributes in the same order; nil when none does.
func (s State) Since(before State) []datatype.AttributeID {
	var ids []datatype.AttributeID
	for i, v := range s {
		if !Equal(v.V, before[i].V) {
			ids = append(ids, v.ID)
		}
	}
	return ids
}

// Equal reports two values that read the same: equal in depth, a nil list as
// an empty one. A nullable list, whose null and empty read differently, is
// therefore given as its spec.Nullable or behind a pointer, never bare.
func Equal(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	x, y := reflect.ValueOf(a), reflect.ValueOf(b)
	return x.IsValid() && y.IsValid() && x.Type() == y.Type() && x.Kind() == reflect.Slice && x.Len() == 0 && y.Len() == 0
}
