// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"slices"

	"thingfabric.dev/go-fabric/internal/ordered"
)

// omap is the cache's ordered map, an [ordered.Map] whose loops run over
// copies. The order of its keys is seen: which TXT record is the newest
// among equals, and in which order a scanner meets its cached devices.
type omap[K comparable, V any] struct{ m ordered.Map[K, V] }

func newOmap[K comparable, V any]() *omap[K, V] { return &omap[K, V]{} }

func (o *omap[K, V]) get(k K) (V, bool) { return o.m.Get(k) }
func (o *omap[K, V]) has(k K) bool      { return o.m.Has(k) }
func (o *omap[K, V]) set(k K, v V)      { o.m.Set(k, v) }
func (o *omap[K, V]) len() int          { return o.m.Len() }
func (o *omap[K, V]) clear()            { o.m.Clear() }

func (o *omap[K, V]) del(k K) bool {
	_, ok := o.m.Delete(k)
	return ok
}

// first returns the key set longest ago.
func (o *omap[K, V]) first() (K, bool) {
	k, _, ok := o.m.First()
	return k, ok
}

// snapshotKeys returns the keys in order.
func (o *omap[K, V]) snapshotKeys() []K {
	return slices.AppendSeq(make([]K, 0, o.m.Len()), o.m.Keys())
}

// values returns the values in order.
func (o *omap[K, V]) values() []V {
	return slices.AppendSeq(make([]V, 0, o.m.Len()), o.m.Values())
}
