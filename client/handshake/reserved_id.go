// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake

import (
	"context"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/datatype"
)

// reservedID is the local session id a handshake announces to its peer
// before it has a session: taken from the manager at the start, handed to
// the session once one is registered under it, and given back when the
// handshake ends without one. One goroutine, the handshake's, uses it.
type reservedID struct {
	mgr *exchange.Manager
	id  datatype.SessionID
	// taken is set once a session took the id: it goes back with that
	// session.
	taken bool
}

// reserveID takes a session id of mgr; the caller defers [reservedID.release].
func reserveID(ctx context.Context, mgr *exchange.Manager) (*reservedID, error) {
	id, err := mgr.AllocateSessionID(ctx)
	if err != nil {
		return nil, err
	}
	return &reservedID{mgr: mgr, id: id}, nil
}

// registered notes the outcome of registering the session under the id.
func (r *reservedID) registered(s *exchange.Session, err error) (*exchange.Session, error) {
	r.taken = err == nil
	return s, err
}

// release gives the id back unless a session took it.
func (r *reservedID) release() {
	if !r.taken {
		r.mgr.ReleaseSessionID(r.id)
	}
}
