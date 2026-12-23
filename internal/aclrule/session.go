// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package aclrule

import (
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// Session is what a secure session says of the peer at its other end and of
// what it carries, read from the session at one moment.
type Session struct {
	// AuthMode is how the session was established: over PASE, also once a
	// fabric adopted it, or over CASE.
	AuthMode datatype.AuthMode
	// Fabric is the session's fabric, 0 for a commissioning session without
	// one.
	Fabric datatype.FabricIndex
	// Peer and CATs are the peer's node id and tags, Local this node's id on
	// Fabric.
	Peer  datatype.NodeID
	CATs  []uint32
	Local datatype.NodeID
	// LargeMessage and MaxPayload are the session's transport's
	// ([contract.Subject]).
	LargeMessage bool
	MaxPayload   int
}

// SubjectOfSession is the subject a request on s acts for. It is the zero subject,
// which every gate refuses, for a session that names nobody the gates know how
// to judge: established neither over PASE nor over CASE; with a fabric index
// that is no fabric's; and, unless it is a commissioning session, without a
// fabric or without a peer node.
//
// matter.js refuses a node subject without a fabric
// (packages/protocol/src/interaction/FabricAccessControl.ts:337-341 at
// effbe2151), and connectedhomeip leaves such a descriptor at kNone
// (src/access/SubjectDescriptor.h:35-36 at 043d5633). A peer node id of 0 is
// matter.js's PASE branch (FabricAccessControl.ts:320-327), which the session's
// auth mode answers here; refusing it on a session that is not PASE is this
// module's rule, stricter than matter.js.
func SubjectOfSession(s Session) contract.Subject {
	pase := s.AuthMode == datatype.AuthModePASE
	switch {
	case !pase && s.AuthMode != datatype.AuthModeCASE,
		s.Fabric != 0 && !s.Fabric.IsValid(),
		!pase && (s.Fabric == 0 || s.Peer == 0):
		return contract.Subject{}
	}
	subject := contract.Subject{
		AuthMode: s.AuthMode, Fabric: s.Fabric, NodeID: s.Peer, CATs: s.CATs,
		LargeMessage: s.LargeMessage, MaxPayload: s.MaxPayload,
	}
	if s.Fabric != 0 {
		subject.LocalNodeID = s.Local
	}
	return subject
}
