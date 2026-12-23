// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"iter"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// table is a sync.Map of one key and one value type. A lookup under a key of
// another type, which a bare sync.Map answers with nothing, does not compile,
// and what a lookup returns needs no assertion. The zero value is empty and
// ready.
type table[K, V comparable] struct{ m sync.Map }

// Load returns key's value; ok is false when the table does not hold it.
func (t *table[K, V]) Load(key K) (value V, ok bool) { return typed[V](t.m.Load(key)) }

// Store sets key's value.
func (t *table[K, V]) Store(key K, value V) { t.m.Store(key, value) }

// LoadOrStore returns key's value, or stores value; loaded says which.
func (t *table[K, V]) LoadOrStore(key K, value V) (actual V, loaded bool) {
	held, loaded := t.m.LoadOrStore(key, value)
	actual, _ = held.(V)
	return actual, loaded
}

// Swap sets key's value and returns the one before.
func (t *table[K, V]) Swap(key K, value V) (previous V, loaded bool) {
	return typed[V](t.m.Swap(key, value))
}

// LoadAndDelete takes key's value out: of several callers at once, one gets it.
func (t *table[K, V]) LoadAndDelete(key K) (value V, loaded bool) {
	return typed[V](t.m.LoadAndDelete(key))
}

// Delete removes key.
func (t *table[K, V]) Delete(key K) { t.m.Delete(key) }

// CompareAndDelete removes key while its value is old and reports whether it
// did.
func (t *table[K, V]) CompareAndDelete(key K, old V) bool { return t.m.CompareAndDelete(key, old) }

// All yields the entries as sync.Map.Range does: a loop may change the table.
func (t *table[K, V]) All() iter.Seq2[K, V] {
	return func(yield func(K, V) bool) {
		t.m.Range(func(k, v any) bool {
			key, _ := k.(K)
			value, _ := v.(V)
			return yield(key, value)
		})
	}
}

// typed is a value of a sync.Map as the one type it holds.
func typed[V any](raw any, ok bool) (value V, held bool) {
	value, _ = raw.(V)
	return value, ok
}

// onSession yields the entries of t that are of an exchange of sessionID.
func onSession[V comparable](t *table[mrp.ExchangeKey, V], sessionID datatype.SessionID) iter.Seq2[mrp.ExchangeKey, V] {
	return func(yield func(mrp.ExchangeKey, V) bool) {
		for key, value := range t.All() {
			if key.SessionID == sessionID && !yield(key, value) {
				return
			}
		}
	}
}
