// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package operational

// This file installs the module-internal seams of internal/sessionseam. It
// declares no exported identifier on purpose: an install under a chosen id
// is what the stake installs exist to refuse in production. See the
// sessionseam package doc.

import (
	"errors"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/sessionseam"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// errSeamManager is the error of a seam hook handed something other than a
// *Manager.
var errSeamManager = errors.New("operational: sessionseam: not a *operational.Manager")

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
}
