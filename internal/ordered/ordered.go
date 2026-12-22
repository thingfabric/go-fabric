// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package ordered is the module's map that iterates in the order its keys
// were added, for the tables whose order is seen: on the wire, in a list a
// host reads, or in the order callbacks run.
package ordered

import (
	"iter"
)

// Map is a map that iterates in insertion order. Setting a key it holds
// keeps the key's place; a key deleted and set again goes to the end. The
// zero value is empty and ready for use. It is not safe for concurrent use
// and must not be copied by assignment ([Map.Clone]).
type Map[K comparable, V any] struct {
	index map[K]*entry[K, V]
	// root is the ring's sentinel: root.next is the oldest entry, root.prev
	// the newest. Both are nil until the first Set.
	root entry[K, V]
}

type entry[K comparable, V any] struct {
	key        K
	value      V
	prev, next *entry[K, V]
}

// Len returns the number of keys.
func (m *Map[K, V]) Len() int { return len(m.index) }

// Get returns key's value; ok is false when the map does not hold it.
func (m *Map[K, V]) Get(key K) (value V, ok bool) {
	e, ok := m.index[key]
	if !ok {
		return value, false
	}
	return e.value, true
}

// Has reports whether the map holds key.
func (m *Map[K, V]) Has(key K) bool {
	_, ok := m.index[key]
	return ok
}

// Set stores value under key.
func (m *Map[K, V]) Set(key K, value V) {
	if e, ok := m.index[key]; ok {
		e.value = value
		return
	}
	if m.index == nil {
		m.index = map[K]*entry[K, V]{}
		m.root.prev, m.root.next = &m.root, &m.root
	}
	last := m.root.prev
	e := &entry[K, V]{key: key, value: value, prev: last, next: &m.root}
	last.next, m.root.prev = e, e
	m.index[key] = e
}

// Delete removes key and returns the value it had.
func (m *Map[K, V]) Delete(key K) (value V, ok bool) {
	e, ok := m.index[key]
	if !ok {
		return value, false
	}
	delete(m.index, key)
	e.prev.next, e.next.prev = e.next, e.prev
	return e.value, true
}

// First returns the entry that comes first, the one held longest; ok is
// false when the map is empty. Taking it off with [Map.Delete] drains the
// map as a queue, or keeps a bounded one within its bound.
func (m *Map[K, V]) First() (key K, value V, ok bool) {
	if len(m.index) == 0 {
		return key, value, false
	}
	e := m.root.next
	return e.key, e.value, true
}

// Clear removes every entry.
func (m *Map[K, V]) Clear() { *m = Map[K, V]{} }

// All returns the entries in order. The loop may change the map: it visits
// the entries held when it starts, with the value each has when its turn
// comes, and leaves out one deleted before that.
func (m *Map[K, V]) All() iter.Seq2[K, V] {
	return func(yield func(K, V) bool) {
		held := make([]*entry[K, V], 0, len(m.index))
		if m.index != nil {
			for e := m.root.next; e != &m.root; e = e.next {
				held = append(held, e)
			}
		}
		for _, e := range held {
			if m.index[e.key] == e && !yield(e.key, e.value) {
				return
			}
		}
	}
}

// Keys returns the keys in order, as [Map.All] visits them.
func (m *Map[K, V]) Keys() iter.Seq[K] {
	return func(yield func(K) bool) {
		for k := range m.All() {
			if !yield(k) {
				return
			}
		}
	}
}

// Values returns the values in order, as [Map.All] visits them.
func (m *Map[K, V]) Values() iter.Seq[V] {
	return func(yield func(V) bool) {
		for _, v := range m.All() {
			if !yield(v) {
				return
			}
		}
	}
}

// Clone returns a map of its own with the same entries; the values are
// copied by assignment.
func (m *Map[K, V]) Clone() *Map[K, V] {
	out := &Map[K, V]{}
	for k, v := range m.All() {
		out.Set(k, v)
	}
	return out
}
