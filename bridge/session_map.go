// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"

	"thingfabric.dev/go-fabric/datatype"
)

// sessionMap is a sync.Map keyed by session id. The key's type is the
// method's parameter, so the compiler holds every store and every lookup
// to one key type: a bare sync.Map takes any key and finds nothing under
// a key of another type, silently.
type sessionMap struct{ m sync.Map }

// Load is sync.Map.Load.
func (s *sessionMap) Load(id datatype.SessionID) (any, bool) { return s.m.Load(id) }

// Store is sync.Map.Store.
func (s *sessionMap) Store(id datatype.SessionID, v any) { s.m.Store(id, v) }

// LoadOrStore is sync.Map.LoadOrStore.
func (s *sessionMap) LoadOrStore(id datatype.SessionID, v any) (any, bool) {
	return s.m.LoadOrStore(id, v)
}

// LoadAndDelete is sync.Map.LoadAndDelete.
func (s *sessionMap) LoadAndDelete(id datatype.SessionID) (any, bool) {
	return s.m.LoadAndDelete(id)
}

// Delete is sync.Map.Delete.
func (s *sessionMap) Delete(id datatype.SessionID) { s.m.Delete(id) }

// CompareAndDelete is sync.Map.CompareAndDelete.
func (s *sessionMap) CompareAndDelete(id datatype.SessionID, old any) bool {
	return s.m.CompareAndDelete(id, old)
}

// Range is sync.Map.Range over the typed keys.
func (s *sessionMap) Range(f func(id datatype.SessionID, v any) bool) {
	s.m.Range(func(k, v any) bool {
		id, _ := k.(datatype.SessionID) // every key is stored through the typed methods above
		return f(id, v)
	})
}
