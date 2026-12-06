// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package operational

// This file installs the module-internal seams of internal/sessionseam. It
// declares no exported identifier on purpose: an install under a chosen id
// is what the stake installs exist to refuse in production, and the close
// of one entry is the node facade's, not a consumer's. See the sessionseam
// package doc.

import (
	"errors"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/sessionseam"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// errSeamManager is the error of a seam hook handed something other than a
// *Manager.
var errSeamManager = errors.New("operational: sessionseam: not a *operational.Manager")

// errSeamStake is the error of an install hook handed something other than
// a Stake.
var errSeamStake = errors.New("operational: sessionseam: not an operational.Stake")

func init() {
	sessionseam.OpenAt = func(mgr any, id datatype.SessionID, initiator bool, fabricIndex datatype.FabricIndex, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, peerCATs []uint32, keys sigma.SessionKeys) (any, error) {
		m, ok := mgr.(*Manager)
		if !ok || m == nil {
			return nil, errSeamManager
		}
		e, err := m.openFromSigma(id, nil, fabricIndex, localNodeID, peerNodeID, peerSessionID, peerCATs, keys, initiator, false)
		if err != nil {
			return nil, err
		}
		return e, nil
	}
	sessionseam.CloseEntry = func(mgr, entry any) bool {
		m, ok := mgr.(*Manager)
		if !ok || m == nil {
			return false
		}
		e, ok := entry.(*Entry)
		return ok && m.closeEntry(e)
	}
	sessionseam.OpenEstablishing = func(mgr, stake any, fabricIndex datatype.FabricIndex, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, peerCATs []uint32, keys sigma.SessionKeys) (any, error) {
		m, ok := mgr.(*Manager)
		if !ok || m == nil {
			return nil, errSeamManager
		}
		s, ok := stake.(Stake)
		if !ok {
			return nil, errSeamStake
		}
		e, err := m.openFromSigma(s.ID, &s, fabricIndex, localNodeID, peerNodeID, peerSessionID, peerCATs, keys, false, true)
		if err != nil {
			return nil, err
		}
		return e, nil
	}
	sessionseam.CompleteEstablishment = func(mgr, entry any) bool {
		m, ok := mgr.(*Manager)
		if !ok || m == nil {
			return false
		}
		e, ok := entry.(*Entry)
		return ok && m.completeEstablishment(e)
	}
}
