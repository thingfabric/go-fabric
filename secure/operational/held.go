// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import (
	"slices"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
)

// HeldSession is what the manager knows of a CASE session another session
// table of the node keeps under an id of this manager's space
// ([Manager.HoldStake]): the subject the supersession rule compares. The
// keys, the counters and the traffic are the other table's.
type HeldSession struct {
	// FabricIndex is the session's fabric.
	FabricIndex datatype.FabricIndex
	// PeerNodeID is the peer's operational node id.
	PeerNodeID datatype.NodeID
	// PeerCATs are the CASE Authenticated Tags of the peer's NOC.
	PeerCATs []uint32
}

// heldEntry marks an [Entry] whose id is held for another table's session.
// Its fields are guarded by the manager's mu.
type heldEntry struct {
	// established is set once the session's handshake completed: from
	// then on session says whose it is and the supersession rule sees it.
	established bool
	session     HeldSession
}

// HoldStake turns the stake s into a hold: its id stays taken for a session
// another table of the node keeps, for as long as that session lives, until
// [Manager.ReleaseStake] gives it back. Two stacks that take their session
// ids from one manager so never give two sessions one id, and a session id
// names one session of the node.
//
// The manager keeps no session under a held id: [Manager.Get] and every
// lookup, count and listing of sessions leave it out, no close and no sweep
// of the manager touches it — the idle reaper and the allocator at a full
// table included, which take back a stake — and nothing is installed under
// it. ErrStakeLost is the answer for a stake that no longer holds its id.
// Holding a held stake again is a no-op.
//
// The module's own: matter.js keeps the sessions of both roles in one
// SessionManager and needs no hold
// (packages/protocol/src/session/SessionManager.ts:627-645 at effbe2151,
// one id allocator).
func (m *Manager) HoldStake(s Stake) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.holdsLocked(s) {
		return ErrStakeLost
	}
	if s.e.held == nil {
		s.e.held = &heldEntry{}
	}
	return nil
}

// EstablishHeld says that the session the held stake s stands for is
// established, and whose it is. From now on the supersession rule covers it
// in both directions ([Manager.SetOnSessionSuperseded]): it supersedes the
// peer's older sessions, this manager's and the held ones, now, in the
// establishment order of this manager's own sessions; and a session
// established later, whichever table keeps it, supersedes it. It takes no
// place in the peer's budget ([MaxSessionsPerPeer]) and evicts nothing, as a
// session this node opened. It reports false when s holds no id any more,
// is not held, names no CASE subject, or was established already.
//
// The hook must not run into a lock the caller holds, as at every
// establishment.
//
// Mirrors matter.js packages/protocol/src/session/SessionManager.ts:750-769
// and :1233-1250 at effbe2151: a session of either role supersedes and is
// superseded.
func (m *Manager) EstablishHeld(s Stake, session HeldSession) bool {
	if !session.FabricIndex.IsValid() || session.PeerNodeID == 0 {
		return false
	}
	m.establishMu.Lock()
	defer m.establishMu.Unlock()
	m.mu.Lock()
	if !m.holdsLocked(s) || s.e.held == nil || s.e.held.established {
		m.mu.Unlock()
		return false
	}
	session.PeerCATs = slices.Clone(session.PeerCATs)
	s.e.held.session, s.e.held.established = session, true
	s.e.createdAtMono = clock.MonotonicOf(m.clk())
	m.indexPeerLocked(s.e)
	superseded := m.supersededByLocked(s.e)
	m.mu.Unlock()
	m.fireOnSessionSuperseded(superseded, s.e)
	return true
}

// holdsLocked reports whether s's id is still s's: its stake or its hold.
// Caller holds m.mu.
func (m *Manager) holdsLocked(s Stake) bool {
	return s.e != nil && s.e.session == nil && m.sessions[s.ID] == s.e
}

// caseSubject is the subject of the CASE session e stands for, this
// manager's or a held one; ok is false for an entry that stands for none.
// Caller holds m.mu.
func (e *Entry) caseSubject() (subject HeldSession, ok bool) {
	switch {
	case e.session != nil:
		return HeldSession{FabricIndex: e.FabricIndex(), PeerNodeID: e.session.PeerNodeID(), PeerCATs: e.session.PeerCATs()}, true
	case e.held != nil && e.held.established:
		return e.held.session, true
	}
	return HeldSession{}, false
}
