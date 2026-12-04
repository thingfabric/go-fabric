// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package paritytest

import (
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// OneCommitSetter is a cluster server a host sets attributes of
// (specserver.AttributeSetter) and that tells its change listeners of
// them ([contract.AttributeChangeNotifier]).
type OneCommitSetter interface {
	MatterRead(attrID uint32) (value any, ok bool)
	SetAttributes(values map[uint32]any) error
	OnAttributeChange(cb func(change contract.Change)) (unsubscribe func())
}

// SetIsOneCommit is the guard behind F-db91886c-10: one host set is one
// commit. It sets values — at least two attributes — on srv in one
// SetAttributes and fails tb unless srv is of type name (as %T prints it),
// the set is accepted, every attribute of values reads differently after
// it than before (the premise: the set changes each of them), and the
// change listeners heard exactly one [contract.Change], naming every
// attribute of values. The bridge advances a cluster's DataVersion once
// per Change, so one Change is one advance, as matter.js advances a
// datasource's version once per commit that changed a value.
//
// The coverage test in this package holds every SetAttributes of a
// cluster server under cluster/ to a call of this function naming its
// type, or to an entry that says why the measurement is not performable.
func SetIsOneCommit(tb testing.TB, name string, srv OneCommitSetter, values map[uint32]any) {
	tb.Helper()
	if got := fmt.Sprintf("%T", srv); got != name {
		tb.Fatalf("SetIsOneCommit: the server is %s, the call names %s", got, name)
	}
	if len(values) < 2 {
		tb.Fatalf("%s: SetIsOneCommit needs a set of two attributes or more, got %d", name, len(values))
	}
	ids := slices.Sorted(func(yield func(uint32) bool) {
		for id := range values {
			if !yield(id) {
				return
			}
		}
	})
	before := map[uint32]any{}
	for _, id := range ids {
		before[id], _ = srv.MatterRead(id)
	}
	var (
		mu      sync.Mutex
		changes []contract.Change
	)
	unsubscribe := srv.OnAttributeChange(func(c contract.Change) {
		mu.Lock()
		changes = append(changes, c)
		mu.Unlock()
	})
	err := srv.SetAttributes(values)
	unsubscribe()
	mu.Lock()
	defer mu.Unlock()
	if err != nil {
		tb.Fatalf("%s: SetAttributes(%v): %v", name, values, err)
	}
	for _, id := range ids {
		if after, _ := srv.MatterRead(id); reflect.DeepEqual(after, before[id]) {
			tb.Fatalf("%s: attribute 0x%04X reads %v before and after the set: the set does not change it", name, id, after)
		}
	}
	if len(changes) != 1 {
		tb.Fatalf("%s: one SetAttributes of %04X fired OnAttributeChange %d times (%v), want 1", name, ids, len(changes), changes)
	}
	for _, id := range ids {
		if !slices.Contains(changes[0].Attributes, id) {
			tb.Errorf("%s: the one Change %v does not name attribute 0x%04X", name, changes[0].Attributes, id)
		}
	}
}
