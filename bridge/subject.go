// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// sessionSubject is the subject a request on sessionID acts for
// ([contract.Subject]): the PASE auth mode for a commissioning session —
// which keeps its implicit Administer grant after AddNOC adopted it onto a
// fabric — and the CASE auth mode for any other secure session, with the
// session's fabric, the peer's node id and CATs, this node's id on that
// fabric, and the request's FabricFiltered flag. An unsecured session
// (sessionID 0), and a session that is not PASE and names no fabric in
// 1..254 or no peer node, has no subject: the zero value, which every gate
// refuses.
//
// The bridge hands the subject to the im handlers as a parameter and
// carries it between its own steps of one interaction in the context
// ([contract.WithSubject]); a step that finds none reads the zero subject
// and refuses.
func (b *Bridge) sessionSubject(sessionID datatype.SessionID, fabricFiltered bool) contract.Subject {
	if sessionID == 0 {
		return contract.Subject{}
	}
	s := contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: b.resolveSessionFabric(sessionID), FabricFiltered: fabricFiltered}
	if b.resolveSessionPASE(sessionID) {
		s.AuthMode = contract.AuthModePASE
	}
	s.NodeID, s.CATs = b.resolveSessionSubject(sessionID)
	if !s.IsPASE() && (!s.Fabric.IsValid() || s.NodeID == 0) {
		// Not a commissioning session, and the session names no fabric
		// or no peer node: nothing says it is CASE. matter.js refuses a
		// node subject without a fabric (FabricAccessControl.ts:337-341
		// at db91886c), connectedhomeip leaves the descriptor at kNone
		// (src/access/SubjectDescriptor.h:35-36 at 6170af84). A peer node
		// id of 0 is matter.js's PASE branch (FabricAccessControl.ts:320-327),
		// which the PASE resolver answers here; refusing it on a session
		// that is not PASE is this module's rule, stricter than matter.js.
		return contract.Subject{}
	}
	s.LocalNodeID = b.localNodeIDFor(sessionID, s.Fabric)
	return s
}
