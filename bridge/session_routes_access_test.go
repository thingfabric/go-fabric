// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import "thingfabric.dev/go-fabric/datatype"

// Test access to the sessionRoutes component's state: the only test file
// that may touch its fields (TestBridgeComponentStateIsPrivate).

// lock and unlock take and release the route lock, under which a test
// reads or sets a connRoute's session count and handshake holds.
func (s *sessionRoutes) lock()   { s.mu.Lock() }
func (s *sessionRoutes) unlock() { s.mu.Unlock() }

// lockFree reports whether the route lock is free at this moment.
func (s *sessionRoutes) lockFree() bool {
	if !s.mu.TryLock() {
		return false
	}
	s.mu.Unlock()
	return true
}

// storePeer, loadPeer and deletePeer set, read and drop a session's route
// entry as the receive path would, without the connection counts.
func (s *sessionRoutes) storePeer(sid datatype.SessionID, v any) { s.peerAddrs.Store(sid, v) }

func (s *sessionRoutes) loadPeer(sid datatype.SessionID) (any, bool) { return s.peerAddrs.Load(sid) }
func (s *sessionRoutes) deletePeer(sid datatype.SessionID)           { s.peerAddrs.Delete(sid) }

// loadConn, storeConn and rangeConns read and set the connection routes.
func (s *sessionRoutes) loadConn(c any) (any, bool)       { return s.conns.Load(c) }
func (s *sessionRoutes) storeConn(c, v any)               { s.conns.Store(c, v) }
func (s *sessionRoutes) rangeConns(f func(c, v any) bool) { s.conns.Range(f) }
