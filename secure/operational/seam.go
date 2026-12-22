// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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

// errSeamManager is the error of the seam's install handed a nil manager.
var errSeamManager = errors.New("operational: sessionseam: nil manager")

func init() {
	sessionseam.OpenAt = openAt
}

// openAt is the install under a chosen id (sessionseam.OpenAt).
func openAt(m *Manager, id datatype.SessionID, initiator bool, fabricIndex datatype.FabricIndex, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, peerCATs []uint32, keys sigma.SessionKeys) (*Entry, error) {
	if m == nil {
		return nil, errSeamManager
	}
	return m.openFromSigma(id, nil, fabricIndex, localNodeID, peerNodeID, peerSessionID, peerCATs, keys, initiator, false, nil, nil)
}
