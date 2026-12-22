// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import (
	"fmt"
	"sync/atomic"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/secure/channel"
)

// listeners is who a [Manager] tells of its sessions, and whom it asks:
// lists, which anyone joins, and slots, which hold one function each. All
// are called without a lock of the session table.
type listeners struct {
	closed  observe.Listeners[datatype.SessionID]
	evicted observe.Listeners[eviction]

	paseClosed slot[func(datatype.SessionID)]
	notice     slot[func(datatype.SessionID, *channel.Session)]
	reannounce slot[func(datatype.FabricIndex)]
	peerGone   slot[func(datatype.FabricIndex, datatype.NodeID, PeerGoneCause)]
	superseded slot[func(olderID, newerID datatype.SessionID)]
	reapExempt slot[func(datatype.SessionID) bool]
}

// slot holds one function, or none.
type slot[F any] struct{ fn atomic.Pointer[F] }

// set puts fn into the slot; held false, for a nil fn, empties it.
func (s *slot[F]) set(fn F, held bool) {
	if !held {
		s.fn.Store(nil)
		return
	}
	s.fn.Store(&fn)
}

func (s *slot[F]) get() (fn F, ok bool) {
	if p := s.fn.Load(); p != nil {
		return *p, true
	}
	return fn, false
}

// eviction is one [Manager.OnSessionEvicted] emission.
type eviction struct {
	id    datatype.SessionID
	cause EvictionCause
}

func (l *listeners) tellEvicted(sessions []*Entry, cause EvictionCause) {
	for _, e := range sessions {
		l.evicted.Emit(nil, "operational.session_evicted.observer_panic", "session_evicted", eviction{id: e.sessionID, cause: cause})
	}
}

// tellClosed runs, session by session, the close observers and for a PASE
// session its slot. A panic of one is logged and the rest still run.
func (l *listeners) tellClosed(entries []*Entry) {
	paseClosed, ok := l.paseClosed.get()
	for _, e := range entries {
		l.closed.Emit(nil, "operational.session_close.observer_panic", "session_closed", e.sessionID)
		if ok && e.IsPASE() {
			observe.Contain(nil, "operational.session_close.observer_panic", "pase_session_closed", func() { paseClosed(e.sessionID) })
		}
	}
}

func (l *listeners) tellSuperseded(older []*Entry, newer *Entry) {
	superseded, ok := l.superseded.get()
	if !ok {
		return
	}
	for _, e := range older {
		superseded(e.sessionID, newer.sessionID)
	}
}

// OnSessionClose registers fn as an observer of every closed session and
// returns the function that removes it. fn runs once per session after the
// session left the table, whatever ended it.
//
// Every observer sees every close, in the order the observers were
// registered, and for a PASE session before the
// [Manager.SetOnPaseSessionClose] function. An observer may call back into
// the manager, with one exception: an establishment that takes over the id of
// a live session — only internal/sessionseam.OpenAt does — closes that
// session within the establishment order, so an observer must not establish a
// CASE session on this manager. One that panics is logged, and the others
// still run. A nil fn registers nothing; calling stop more than once is safe.
func (m *Manager) OnSessionClose(fn func(sessionID datatype.SessionID)) (stop func()) {
	return m.on.closed.Add(fn)
}

// SetOnPaseSessionClose sets the function called with the id of each closed
// session that was established via PASE, after the [Manager.OnSessionClose]
// observers. A session [Manager.AdoptFabricIndex] put onto a fabric still
// counts as one. The bridge announces the commissionable node again on it, as
// matter.js does when a PASE session is deleted
// (packages/protocol/src/protocol/DeviceAdvertiser.ts:152-161 at effbe2151).
// nil clears it.
func (m *Manager) SetOnPaseSessionClose(fn func(sessionID datatype.SessionID)) {
	m.on.paseClosed.set(fn, fn != nil)
}

// SetGracefulCloseNotifier sets the function that sends a peer the
// CloseSession of a session this node ends on its own: the idle reaper, a
// full table, an id installed over, the node's stop. The session is handed
// over while its keys can still seal the message. A close the peer asked for
// or caused with a command, a lost peer and a peer over
// [MaxSessionsPerPeer] send nothing.
//
// matter.js: the gracefulClose event of
// packages/protocol/src/session/NodeSession.ts:490-496, which
// packages/protocol/src/protocol/ExchangeManager.ts:767 answers with the
// message, both at effbe2151.
//
// fn sends one datagram at best effort and returns; it must not change the
// session table. nil clears it.
func (m *Manager) SetGracefulCloseNotifier(fn func(sessionID datatype.SessionID, sess *channel.Session)) {
	m.on.notice.set(fn, fn != nil)
}

// SetReannounceTrigger sets the function called with a fabric whose
// operational service is to be announced again, because a close left one of
// its peers without a session: the peer can then find the node and establish
// anew. It is called once per such peer, with index 0 for a PASE session.
// The stop of the node, the removal of a fabric and the per-peer cap call
// nothing.
//
// matter.js: packages/protocol/src/protocol/DeviceAdvertiser.ts:131-150 at
// effbe2151, for each deleted session of an established one.
//
// fn should not block. nil clears it.
func (m *Manager) SetReannounceTrigger(fn func(fabricIndex datatype.FabricIndex)) {
	m.on.reannounce.set(fn, fn != nil)
}

// PeerGoneCause is why a peer has no live session left
// ([Manager.SetOnPeerGone]).
type PeerGoneCause uint8

const (
	// PeerGoneClosed is a close that proves no loss: by the peer, by a
	// closed TCP connection, by the idle reaper, by a full table. The peer
	// may well be reachable.
	PeerGoneClosed PeerGoneCause = iota
	// PeerGoneLost is an exchange of this node that went unanswered
	// ([Manager.ClosePeerLostBefore]).
	PeerGoneLost
)

// String names the cause for logs.
func (c PeerGoneCause) String() string {
	switch c {
	case PeerGoneClosed:
		return "closed"
	case PeerGoneLost:
		return "lost"
	default:
		return fmt.Sprintf("PeerGoneCause(%d)", uint8(c))
	}
}

// SetOnPeerGone sets the function called with each peer a close left without
// a live session, and why. It is called where
// [Manager.SetReannounceTrigger]'s function is, after it, but not for a PASE
// session, which has no fabric or peer. A session a newer one supersedes
// leaves that one, so its peer is not gone. The node ends a camera's WebRTC
// sessions of a lost peer on it (#590 item 2, owner decisions 611, 612). fn
// may call back into the manager. nil clears it.
func (m *Manager) SetOnPeerGone(fn func(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, cause PeerGoneCause)) {
	m.on.peerGone.set(fn, fn != nil)
}

// EvictionCause is why the manager closed a session on its own initiative
// ([Manager.OnSessionEvicted]).
type EvictionCause uint8

const (
	// EvictedPerPeer is a peer over [MaxSessionsPerPeer]: its least recently
	// active session is closed, without a CloseSession.
	EvictedPerPeer EvictionCause = iota
	// EvictedTableFull is a full session table: [Manager.AllocateStake] took
	// the id of the least recently used session.
	EvictedTableFull
	// EvictedIdle is the idle reaper ([Manager.StartReaper]).
	EvictedIdle
)

// String names the cause for logs and reports.
func (c EvictionCause) String() string {
	switch c {
	case EvictedPerPeer:
		return "evicted-per-peer"
	case EvictedTableFull:
		return "evicted-table-full"
	case EvictedIdle:
		return "idle"
	default:
		return fmt.Sprintf("EvictionCause(%d)", uint8(c))
	}
}

// OnSessionEvicted registers fn, called with each session the manager closes
// on its own initiative and with the cause, and returns the function that
// removes it. An eviction is told before the close of its session, so an
// observer that records why a session closed has the cause first; no other
// close is told here. The observers run in the order of their registration
// and must not block; one that panics is logged, and the others still run. A
// nil fn registers nothing; calling stop more than once is safe.
func (m *Manager) OnSessionEvicted(fn func(sessionID datatype.SessionID, cause EvictionCause)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return m.on.evicted.Add(func(e eviction) { fn(e.id, e.cause) })
}

// SetReapExemption sets the function the idle reaper ([Manager.StartReaper])
// asks before it closes an idle session: true spares it for this sweep. The
// bridge spares a session that carries a live subscription, whose
// MinIntervalFloor may keep it silent for longer than [SessionIdleTimeout]
// (review II, R2-P2-sess-02, owner decision 43). matter.js has no idle reaper
// (BD-Matter-IdleSessionReaper). nil clears it.
func (m *Manager) SetReapExemption(fn func(sessionID datatype.SessionID) bool) {
	m.on.reapExempt.set(fn, fn != nil)
}

// SetOnSessionSuperseded sets the function called when a CASE session is
// established, once per older session it supersedes and in the order of their
// creation, with both ids. A session supersedes an older established one of
// the same fabric, peer node and set of CASE Authenticated Tags, whoever
// initiated either. It closes nothing: the older session stays open until it
// is evicted, its peer is lost or it is closed.
//
// The calls of one establishment come before the sessions it evicts are
// closed, so a subscription fn moves has left its session by then, and before
// the calls of the next establishment ([Manager.establishMu]), so it is not
// moved to a session that is superseded already (F-b25ed960-40). Hence fn
// must not open or complete a session on this manager, a caller must not
// establish one while it holds a lock fn takes, and an fn that blocks holds
// up every establishment.
//
// matter.js: packages/protocol/src/session/SessionManager.ts:750-769 and
// :1233-1250 at effbe2151; connectedhomeip:
// src/transport/SecureSessionTable.h:100-120 at 043d5633. nil clears it.
func (m *Manager) SetOnSessionSuperseded(fn func(olderID, newerID datatype.SessionID)) {
	m.on.superseded.set(fn, fn != nil)
}
