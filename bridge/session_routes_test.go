// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
)

// lockCheckingLookup is the session lookup the Bridge reads before it
// binds a route, asserting that the route lock is free when it is asked.
type lockCheckingLookup struct {
	SessionLookup
	b     *Bridge
	t     *testing.T
	sess  *channel.Session
	calls atomic.Int32
}

func (l *lockCheckingLookup) Lookup(datatype.SessionID) (*channel.Session, bool) {
	l.calls.Add(1)
	if !l.b.routes.lockFree() {
		l.t.Error("session lookup asked with the route lock held")
	}
	return l.sess, true
}

// TestSessionRoutesUnderWriterPressure: the Bridge reads what the route
// table needs (the session object, the time) before it calls it, the
// table never calls back into the Bridge under its lock, and binding,
// holding, querying, unbinding and evicting complete while the Bridge's
// write lock is contended.
func TestSessionRoutesUnderWriterPressure(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	lookup := &lockCheckingLookup{b: b, t: t, sess: &channel.Session{}}
	b.mu.Lock()
	b.sessions = lookup
	b.mu.Unlock()
	conn := &fakeConn{}
	key := HandshakeKey{InitiatorNodeID: 1, ExchangeID: 7}
	underWriterPressure(t, b, func() {
		route := b.routeFor(conn)
		b.holdHandshake(route, key, true)
		if session, pase := b.connPASEState(conn); session || !pase {
			t.Errorf("connPASEState = %v, %v; want no session, a PASE in flight", session, pase)
		}
		b.bindSessionRoute(5, route)
		b.bindSessionRoute(6, route)
		b.releaseHandshake(route, key)
		if !b.connHasSecureSession(conn) {
			t.Error("no session bound to the connection")
		}
		b.unbindSessionRoute(5)
		if got := b.evictConn(conn); len(got) != 1 || got[0] != 6 {
			t.Errorf("evictConn = %v, want [6]", got)
		}
	})
	if !b.routes.lockFree() {
		t.Error("route lock still held")
	}
	if lookup.calls.Load() == 0 {
		t.Fatal("the session lookup was never asked")
	}
}
