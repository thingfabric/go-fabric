// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
)

// FillTableForTest fills every free session id of m with a live session
// of fabric that carried a message — a full table, as AllocateStake's
// eviction needs it, without opening 65535 sessions one by one. drop
// takes the fillers out again without a close, so no close observer
// sees them.
func FillTableForTest(t *testing.T, m *Manager, fabric datatype.FabricIndex) (drop func()) {
	t.Helper()
	keys := lifecycleKeys(1)
	sess, err := channel.New(channel.Config{EncryptKey: keys.R2IKey[:], DecryptKey: keys.I2RKey[:], LocalNodeID: 1, PeerNodeID: 2})
	if err != nil {
		t.Fatal(err)
	}
	now := m.clk().Now()
	var filled []*Entry
	m.mu.Lock()
	for n := range datatype.SessionID(SessionIDSpace) {
		id := n + 1
		if _, in := m.sessions[id]; in {
			continue
		}
		e := &Entry{
			sessionID: id, fabricIndex: fabric, session: sess,
			lastActivity: now, lastActivityMono: 1, createdAt: now,
		}
		m.sessions[id] = e
		filled = append(filled, e)
	}
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, e := range filled {
			if m.sessions[e.sessionID] == e {
				delete(m.sessions, e.sessionID)
			}
		}
	}
}
