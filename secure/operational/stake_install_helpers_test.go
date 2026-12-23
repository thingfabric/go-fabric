// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import (
	"errors"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// openStaked installs an established CASE responder session under the
// stake s the way a responder does: OpenEstablishing, then
// CompleteEstablishment. There is no install of an established responder
// session (review wave B, #75).
func openStaked(m *Manager, s Stake, fabricIndex datatype.FabricIndex, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, peerCATs []uint32, keys sigma.SessionKeys) (*Entry, error) {
	e, err := m.OpenEstablishing(s, CASESession{FabricIndex: fabricIndex, LocalNodeID: localNodeID, PeerNodeID: peerNodeID, PeerSessionID: peerSessionID, PeerCATs: peerCATs, Keys: keys})
	if err != nil {
		return nil, err
	}
	if !m.CompleteEstablishment(e) {
		return nil, errNotEstablished
	}
	return e, nil
}

// errNotEstablished is openStaked's error for a session the manager did
// not complete.
var errNotEstablished = errors.New("test: the session was not established")

// openSigmaFresh installs an established CASE responder session under a
// freshly staked id, with no peer session id and no CATs (openStaked).
func openSigmaFresh(m *Manager, fabricIndex datatype.FabricIndex, localNodeID, peerNodeID datatype.NodeID, keys sigma.SessionKeys) (*Entry, error) {
	s, err := m.AllocateStake()
	if err != nil {
		return nil, err
	}
	return openStaked(m, s, fabricIndex, localNodeID, peerNodeID, 0, nil, keys)
}

// openPaseFresh installs a PASE session under a freshly staked id.
func openPaseFresh(m *Manager, localNodeID, peerNodeID datatype.NodeID, peerSessionID datatype.SessionID, sharedSecret []byte) (*Entry, error) {
	s, err := m.AllocateStake()
	if err != nil {
		return nil, err
	}
	return m.OpenFromPase(s, PASESession{LocalNodeID: localNodeID, PeerNodeID: peerNodeID, PeerSessionID: peerSessionID, SharedSecret: sharedSecret})
}
