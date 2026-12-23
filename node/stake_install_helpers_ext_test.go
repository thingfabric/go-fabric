// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
)

// openPaseFresh installs a PASE session under a freshly staked id.
func openPaseFresh(m *operational.Manager, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, sharedSecret []byte) (*operational.Entry, error) {
	s, err := m.AllocateStake()
	if err != nil {
		return nil, err
	}
	return m.OpenFromPase(s, operational.PASESession{LocalNodeID: localNodeID, PeerNodeID: peerNodeID, PeerSessionID: peerSessionID, SharedSecret: sharedSecret})
}
