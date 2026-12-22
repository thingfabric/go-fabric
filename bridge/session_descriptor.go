// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"net"

	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
)

// SessionDescriptor is what a secure session says about the peer on its
// other end, taken from the session in one read
// ([SessionDescriptorResolver]): how the peer authenticated, the session's
// fabric, the peer's node id and CATs, and this node's own node id on that
// fabric. The bridge builds the subject of a request from it
// ([contract.Subject]).
//
// Its shape follows connectedhomeip's subject descriptor, which one call on
// the session returns by value (src/transport/Session.h:260,
// src/access/SubjectDescriptor.h:30-49 at 043d5633) and which
// SecureSession::GetSubjectDescriptor fills in one function from the
// session's members (src/transport/SecureSession.cpp:158-186). LocalNodeID
// is this module's addition: chip's descriptor does not carry it, matter.js
// reads it off the session's fabric (packages/protocol/src/session/NodeSession.ts:355-357
// at effbe2151). connectedhomeip's isCommissioning is not a field: for a
// PASE session it is always true (SecureSession.cpp:188-194), which
// [datatype.AuthModePASE] already says; chip also sets it for a CASE
// session marked as commissioning (SecureSession.cpp:196-201), which this
// module does not model, as matter.js sets it only in its PASE branch
// (FabricAccessControl.ts:323 at effbe2151).
type SessionDescriptor struct {
	// AuthMode is [datatype.AuthModePASE] for a session established over
	// PASE — still after AddNOC adopted it onto a fabric, as chip's
	// AdoptFabricIndex changes only the fabric index of a PASE session
	// (src/transport/SecureSession.h:225-236, SecureSession.cpp:175-178 at
	// 043d5633) — and [datatype.AuthModeCASE] for an operational session.
	// A descriptor with any other mode has no subject: every request on
	// its session is refused.
	AuthMode datatype.AuthMode
	// Fabric is the session's fabric: 0 for a PASE session before AddNOC,
	// the adopted fabric after it, the NOC's fabric for a CASE session.
	Fabric datatype.FabricIndex
	// PeerNodeID is the peer's operational node id on a CASE session; 0
	// names no peer node, and a session that is not PASE without one has
	// no subject.
	PeerNodeID datatype.NodeID
	// PeerCATs are the CASE Authenticated Tags of the peer's NOC, nil on a
	// PASE session. The bridge does not modify the slice.
	PeerCATs []uint32
	// LocalNodeID is this node's operational node id on Fabric. The
	// bridge reads it only for a session with a fabric.
	LocalNodeID datatype.NodeID
}

// SessionDescriptorResolver is a capability the [SessionLookup] must have
// ([ErrSessionDescriptorResolverMissing]): it answers a session's whole
// [SessionDescriptor] from one read of the session, so the subject of a
// request ([contract.Subject]) — and with it the ACL access check, the
// fail-safe's owner, the fabric-scoped reads and Subscribe's per-fabric
// quotas — reflects one state the session actually had. A session closed
// or adopted onto a fabric by AddNOC between two separate reads could
// otherwise yield a subject that no single state of it ever had.
//
// Returning (_, false) says "session not known": a request on it has no
// subject and is refused, never treated as a session without a fabric.
// An [OperationalSessionLookup] has it from its constructor
// ([NewOperationalSessionLookup]).
type SessionDescriptorResolver interface {
	DescriptorFor(sessionID datatype.SessionID) (SessionDescriptor, bool)
}

// DescriptorFor implements [SessionDescriptorResolver]. Returns
// (SessionDescriptor{}, false) for an unknown session and for an adapter
// not built by [NewOperationalSessionLookup].
func (l *OperationalSessionLookup) DescriptorFor(sessionID datatype.SessionID) (SessionDescriptor, bool) {
	if l == nil || l.descriptorFor == nil {
		return SessionDescriptor{}, false
	}
	return l.descriptorFor(sessionID)
}

// descriptorResolutionWired reports whether sessions resolves a session's
// descriptor: it implements [SessionDescriptorResolver]. An
// [OperationalSessionLookup] has the resolver from its constructor; one
// not built by it (a zero value) has none and is refused as well.
func descriptorResolutionWired(sessions SessionLookup) bool {
	if l, ok := sessions.(*OperationalSessionLookup); ok {
		return l != nil && l.descriptorFor != nil
	}
	_, ok := sessions.(SessionDescriptorResolver)
	return ok
}

// describeSessionWith is one [SessionDescriptorResolver.DescriptorFor]
// call on sessions: (_, false) for sessionID 0 (the unsecured channel), a
// lookup without a wired resolver and a session the resolver does not
// know.
func describeSessionWith(sessions SessionLookup, sessionID datatype.SessionID) (SessionDescriptor, bool) {
	if sessionID == 0 {
		return SessionDescriptor{}, false
	}
	resolver, ok := sessions.(SessionDescriptorResolver)
	if !ok || !descriptorResolutionWired(sessions) {
		return SessionDescriptor{}, false
	}
	return resolver.DescriptorFor(sessionID)
}

// describeSession is one read of sessionID's descriptor: from the attached
// session lookup ([describeSessionWith]), or from the session another stack
// of the node keeps under the id ([Bridge.AddForeignSession]). An id both
// know names no one session, so it is described by neither.
func (b *Bridge) describeSession(sessionID datatype.SessionID) (SessionDescriptor, bool) {
	b.mu.RLock()
	sessions := b.sessions
	b.mu.RUnlock()
	d, own := describeSessionWith(sessions, sessionID)
	other, added, known := b.describeForeign(sessionID)
	switch {
	case !added:
		return d, own
	case own:
		b.logSharedSessionID(sessionID)
		return SessionDescriptor{}, false
	}
	return other, known
}

// describeRequestSession is [Bridge.describeSession] for the session a
// request came on over route. A session of another stack is the one the
// route names, as long as the bridge still knows it: one that ended while
// its request was under way has no descriptor, and a later session under its
// id is never taken for it.
func (b *Bridge) describeRequestSession(sessionID datatype.SessionID, route net.Addr) (SessionDescriptor, bool) {
	r, foreign := route.(*foreignRoute)
	if !foreign {
		return b.describeSession(sessionID)
	}
	b.mu.RLock()
	sessions := b.sessions
	b.mu.RUnlock()
	if _, own := describeSessionWith(sessions, sessionID); own {
		b.logSharedSessionID(sessionID)
		return SessionDescriptor{}, false
	}
	if !b.keeps(r) {
		return SessionDescriptor{}, false
	}
	d := r.session.Descriptor()
	return d, d.AuthMode == datatype.AuthModeCASE
}

// resolveSessionFabric is the fabric of sessionID's descriptor, for the
// paths that key on the fabric alone (diagnostics, device load, the ICD
// peer search, retransmission metrics). Answers 0 for sessionID 0 (the
// unsecured channel) and for a session without a fabric (a PASE session
// before AddNOC), and [endpointpkg.FabricIndexUnresolvable] when the
// lookup has no working resolver or does not know the session — "not
// known", which the ACL gates deny (review 2026-11 W2-sec-03), never the
// "before AddNOC" that fabric 0 would claim.
func (b *Bridge) resolveSessionFabric(sessionID datatype.SessionID) datatype.FabricIndex {
	if sessionID == 0 {
		return 0
	}
	d, ok := b.describeSession(sessionID)
	if !ok {
		return endpointpkg.FabricIndexUnresolvable
	}
	return d.Fabric
}

// sessionIsPASE reports whether sessionID's descriptor says PASE; false
// for an unknown session. A path outside a request's interaction that
// must know the session's mode now — AddNOC's adoption, the supersession
// guard — reads it here; a request's own steps read the subject they
// carry ([contract.Subject.IsPASE]).
func (b *Bridge) sessionIsPASE(sessionID datatype.SessionID) bool {
	d, ok := b.describeSession(sessionID)
	return ok && d.AuthMode == datatype.AuthModePASE
}

// localNodeID is this node's node id on the descriptor's fabric, or 0 for
// a session without a fabric or with an unresolvable one, as matter.js
// packages/protocol/src/action/server/EventReadResponse.ts:68 at effbe2151 takes UNSPECIFIED_NODE_ID there. It selects the
// EventFilterIB that applies to this node ([im.NewEventReports]).
func (d SessionDescriptor) localNodeID() datatype.NodeID {
	if d.Fabric == 0 || d.Fabric == endpointpkg.FabricIndexUnresolvable {
		return 0
	}
	return d.LocalNodeID
}

// sessionDescriptorOrUnresolvable is one read of sessionID's descriptor
// for a request that came over route ([Bridge.describeRequestSession]), for
// the paths that take its parts without building a subject (the
// subscription registration and teardown): a known session's descriptor as it is; for an unknown
// one — or a lookup without a resolver — a descriptor of fabric
// [endpointpkg.FabricIndexUnresolvable] and no peer or local node, and for
// sessionID 0 the zero descriptor, as [Bridge.resolveSessionFabric]
// answers.
func (b *Bridge) sessionDescriptorOrUnresolvable(sessionID datatype.SessionID, route net.Addr) SessionDescriptor {
	if sessionID == 0 {
		return SessionDescriptor{}
	}
	d, ok := b.describeRequestSession(sessionID, route)
	if !ok {
		return SessionDescriptor{Fabric: endpointpkg.FabricIndexUnresolvable}
	}
	return d
}
