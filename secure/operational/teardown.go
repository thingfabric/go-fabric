// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import (
	"slices"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// teardownCause is why sessions left the table. It decides who is told
// ([teardownRules]).
type teardownCause uint8

const (
	// teardownClosed is a close by the peer or by the session's holder
	// ([Manager.Close], [Manager.CloseEntry]).
	teardownClosed teardownCause = iota
	// teardownCommand is the consequence of a command: a fabric removed or
	// given a new certificate, a commissioning ended ([Manager.CloseFabric],
	// [Manager.CloseFabricExcept], [Manager.ClosePASESessions]).
	teardownCommand
	// teardownShutdown is the node's stop ([Manager.CloseAllGraceful]).
	teardownShutdown
	// teardownPeerLost is an exchange that went unanswered
	// ([Manager.ClosePeerLostBefore]).
	teardownPeerLost
	// teardownPeerCap is a peer over its [MaxSessionsPerPeer].
	teardownPeerCap
	// teardownTableFull is the session whose id a full table gave to a new
	// handshake ([Manager.AllocateStake]).
	teardownTableFull
	// teardownIdle is the idle reaper ([Manager.StartReaper]).
	teardownIdle
	// teardownDisplaced is a session whose id another one was installed
	// under.
	teardownDisplaced
)

// teardownRule is what a cause does beyond closing the sessions and telling
// the close observers.
type teardownRule struct {
	// notice: the peer is sent a CloseSession first.
	notice bool
	// evicts: the eviction observers are told, with eviction.
	evicts   bool
	eviction EvictionCause
	// departs: a peer left without a session is announced to again and
	// reported gone, with gone.
	departs bool
	gone    PeerGoneCause
}

// teardownRules, by cause.
//
// The peer is told of a close this node decided on. It is not told where it
// asked for the close or caused it with a command, where it does not answer,
// and where it holds too many sessions: matter.js marks the peer lost in the
// last two, and a session of a lost peer closes without a word
// (packages/protocol/src/session/SessionManager.ts:806-808,
// packages/protocol/src/session/NodeSession.ts:412-415, :450-453, :490-496 at
// effbe2151).
//
// The fabric is not announced again where it goes, where the advertiser stops
// with the node, and where the peer has a newer session.
var teardownRules = [...]teardownRule{
	teardownClosed:    {departs: true, gone: PeerGoneClosed},
	teardownCommand:   {},
	teardownShutdown:  {notice: true},
	teardownPeerLost:  {departs: true, gone: PeerGoneLost},
	teardownPeerCap:   {evicts: true, eviction: EvictedPerPeer},
	teardownTableFull: {notice: true, evicts: true, eviction: EvictedTableFull, departs: true, gone: PeerGoneClosed},
	teardownIdle:      {notice: true, evicts: true, eviction: EvictedIdle, departs: true, gone: PeerGoneClosed},
	teardownDisplaced: {notice: true},
}

// teardown ends sessions that have left the table: the peer's notice while
// the keys can still seal it, the keys, the eviction, the close, the peer
// that is gone. A notice due after deadline is not sent; the zero deadline
// sends all. An entry without a session, an id a handshake never used, only
// has its close told. Caller holds no lock of the manager but establishMu.
func (m *Manager) teardown(victims []*Entry, cause teardownCause, deadline time.Time) {
	if len(victims) == 0 {
		return
	}
	rule := teardownRules[cause]
	sessions := slices.DeleteFunc(slices.Clone(victims), func(e *Entry) bool { return e.session == nil })
	if rule.notice {
		m.sendNotices(sessions, deadline)
	}
	for _, e := range sessions {
		e.session.Close()
	}
	if rule.evicts {
		m.on.tellEvicted(sessions, rule.eviction)
	}
	m.on.tellClosed(victims)
	if rule.departs {
		m.tellDepartures(sessions, rule.gone)
	}
}

// sendNotices hands each session to the wire layer's CloseSession, until
// deadline.
func (m *Manager) sendNotices(sessions []*Entry, deadline time.Time) {
	send := m.on.owned().SendCloseSession
	if send == nil {
		return
	}
	for _, e := range sessions {
		if !deadline.IsZero() && m.clk().Now().After(deadline) {
			return
		}
		send(e.sessionID, e.session)
	}
}

// departedPeer is a (fabric, peer) pair that has no session left, and why.
type departedPeer struct {
	fabric datatype.FabricIndex
	peer   datatype.NodeID
	cause  PeerGoneCause
}

// tellDepartures reports each peer of the closed sessions once, when no
// established session of it is left: first the fabrics to announce, then the
// peers that are gone. A session that was still establishing departs from
// nothing; a PASE session is announced as fabric 0 and has no peer to report.
func (m *Manager) tellDepartures(sessions []*Entry, cause PeerGoneCause) {
	reannounce := m.on.owned().Reannounce
	reports := m.on.peerGone.Len() > 0
	if reannounce == nil && !reports {
		return
	}
	m.mu.RLock()
	established := slices.DeleteFunc(slices.Clone(sessions), func(e *Entry) bool { return e.establishing })
	m.mu.RUnlock()
	var departed []departedPeer
	for _, e := range established {
		p := departedPeer{e.FabricIndex(), e.session.PeerNodeID(), cause}
		if !slices.Contains(departed, p) && !m.hasSessionForPeer(p.fabric, p.peer) {
			departed = append(departed, p)
		}
	}
	if reannounce != nil {
		for _, p := range departed {
			reannounce(p.fabric)
		}
	}
	for _, p := range departed {
		if p.fabric != 0 && p.peer != 0 {
			m.on.peerGone.Emit(nil, "operational.peer_gone.observer_panic", "peer_gone", p)
		}
	}
}
