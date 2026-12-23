// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"net"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/aclsubject"
)

// sessionSubject is the subject a request on sessionID acts for
// ([contract.Subject]): the PASE auth mode for a commissioning session —
// which keeps its implicit Administer grant after AddNOC adopted it onto a
// fabric — and the CASE auth mode for any other secure session, with the
// session's fabric, the peer's node id and CATs, this node's id on that
// fabric, and the request's FabricFiltered flag. An unsecured session
// (sessionID 0), a session the lookup does not describe, a descriptor
// whose auth mode is neither PASE nor CASE, one whose fabric is
// [endpoint.FabricIndexUnresolvable] — PASE or not — and one that is not
// PASE and names no fabric in 1..254 or no peer node, has no subject: the
// zero value, which every gate refuses.
//
// Every part comes from one [SessionDescriptorResolver.DescriptorFor]
// call, so the subject is one state the session had — not a fabric read
// before AddNOC adopted the session and a mode read after, nor a peer
// read after it closed. connectedhomeip returns the whole descriptor from
// one call on the session (src/transport/Session.h:260,
// src/transport/SecureSession.cpp:158-186 at 043d5633); matter.js reads
// the session's fabric and subject once, when it builds the interaction's
// context (packages/node/src/behavior/context/server/RemoteActorContext.ts:84-85
// at effbe2151).
//
// The bridge computes it once per interaction, hands it to the im
// handlers as a parameter and carries it between its own steps of that
// interaction in the context ([contract.WithSubject]), as matter.js's
// context carries the values it read (RemoteActorContext.ts:207, :211); a
// step that finds none reads the zero subject and refuses.
func (b *Bridge) sessionSubject(sessionID datatype.SessionID, fabricFiltered bool) contract.Subject {
	return b.sessionSubjectOn(sessionID, fabricFiltered, nil)
}

// sessionSubjectOn is [Bridge.sessionSubject] for a request that came on
// route: LargeMessage states whether the route carries Large Messages
// ([routeCarriesLargeMessages]) — the fact a server whose read answer
// depends on the transport reads (TlsCertificateManagement's certificate
// fields, Core §14.4.5.2). A nil route states false. A request on a session
// another stack keeps is that session's, not whichever has its id by now
// ([Bridge.describeRequestSession]).
func (b *Bridge) sessionSubjectOn(sessionID datatype.SessionID, fabricFiltered bool, route net.Addr) contract.Subject {
	d, ok := b.describeRequestSession(sessionID, route)
	if !ok {
		// Session 0, a lookup without a wired resolver ([Bridge.Start]
		// refuses one, [ErrSessionDescriptorResolverMissing]) or a session
		// the resolver does not know: what is known is "not resolvable",
		// not "before AddNOC" — a PASE subject with fabric 0 would claim
		// the latter.
		return contract.Subject{}
	}
	// A lookup that names the sentinel [endpoint.FabricIndexUnresolvable]
	// says no fabric's index, and so describes no subject.
	subject := aclsubject.OfSession(aclsubject.Session{
		AuthMode: d.AuthMode, Fabric: d.Fabric, Peer: d.PeerNodeID, CATs: d.PeerCATs, Local: d.LocalNodeID,
		LargeMessage: routeCarriesLargeMessages(route),
	})
	if subject.IsPeer() {
		subject.FabricFiltered = fabricFiltered
	}
	return subject
}
