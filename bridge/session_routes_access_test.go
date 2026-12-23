// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"net"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport"
)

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
func (s *sessionRoutes) storePeer(sid datatype.SessionID, addr peerRoute) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bound == nil {
		s.bound = map[datatype.SessionID]boundRoute{}
	}
	s.bound[sid] = boundRoute{addr: addr, owner: s.bound[sid].owner}
}

func (s *sessionRoutes) loadPeer(sid datatype.SessionID) (net.Addr, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.bound[sid]
	return r.addr, ok
}

func (s *sessionRoutes) deletePeer(sid datatype.SessionID) { s.forget(sid) }

// loadConn and connCount read the connection routes.
func (s *sessionRoutes) loadConn(c transport.Conn) (*connRoute, bool) {
	r := s.connRouteOf(c)
	return r, r != nil
}

func (s *sessionRoutes) connCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}
