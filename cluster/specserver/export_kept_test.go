// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import "thingfabric.dev/go-fabric/datatype"

// ServerLockedForTests reports whether s's lock is held by anyone at the
// moment of the call.
func ServerLockedForTests(s *Server) bool {
	if s.mu.TryLock() {
		s.mu.Unlock()
		return false
	}
	return true
}

// ValueLockedForTests is [Server.Value] for a caller that holds s's lock —
// the keep step of [Server.SetAttributesKept].
func ValueLockedForTests(s *Server, attrID datatype.AttributeID) (any, bool) {
	v, ok := s.values[attrID]
	return v, ok
}
