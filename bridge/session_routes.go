// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"maps"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport"
	"thingfabric.dev/go-fabric/transport/udp"
)

// sessionRoutes is the session route table, a state component of the
// Bridge (ADR 0005, amendment of 2026-12-11): the reply route of every
// secure session, the one route of every connection, and the session
// object each binding was made under. Its fields are touched only in this
// file and its test-access file (TestBridgeComponentStateIsPrivate). The
// component names the sessions and connections; the Bridge closes them.
// It takes the time and the session object as arguments, so nothing of
// the Bridge is called under its lock; a [connRoute]'s session count and
// handshake holds are guarded by its mu as well.
type sessionRoutes struct {
	// mu guards the tables below and, of the connections in them, the session
	// counts and handshake holds. It is a leaf lock:
	// nothing of the Bridge and no port is called under it but the two
	// notes to a connection ([sessionTrafficNoter], [sessionsEndedNoter]),
	// which are told in the order the bindings changed.
	mu sync.Mutex

	// bound is the route of each secure session: the source address of the
	// last datagram with a new message counter that decrypted under it, or the
	// connection it runs on, fed by the receive pipeline. The outbound CloseSession sender
	// and the ongoing subscription reporters route on it; matter.js keeps
	// the equivalent association on the session itself via its
	// MessageChannel (packages/protocol/src/session/Session.ts,
	// `get channel()`) and refreshes it from a non-duplicate initiator
	// message that opens a new exchange (ExchangeManager.ts:474-480 at
	// effbe2151; by_design BD-chip-SessionRouteByNewCounter).
	// Entries are dropped on an inbound CloseSession and on every
	// graceful close the operational manager notifies. Teardown paths
	// that skip that notifier (fabric removal, NOC rotation, manager
	// shutdown) leave the entry behind until the id is reused: the
	// id space is uint16 and the next session that draws the same id
	// overwrites it on its first authenticated datagram, so the map
	// stays bounded and cannot outlive a reuse.
	bound map[datatype.SessionID]boundRoute

	// conns maps each connection a message arrived on (a
	// transport.Conn other than the UDP adapter) to its one reply route,
	// so the sessions bound to it can be found when it drops
	// ([sessionRoutes.evict]).
	conns map[transport.Conn]*connRoute

	// foreign are the sessions another stack of the node keeps that
	// peers subscribe on ([Bridge.AddForeignSession]), by session id. None of
	// them is bound.
	foreign map[datatype.SessionID]*foreignRoute
}

// boundRoute is a session's route and the session object it was bound under,
// nil when that was unknown: a reused id is told apart from the session that
// still holds it ([sessionRoutes.bind]).
type boundRoute struct {
	addr  peerRoute
	owner *channel.Session
}

// peerAddr returns the route bound to secure session sid.
func (s *sessionRoutes) peerAddr(sid datatype.SessionID) (peerRoute, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.bound[sid]
	return r.addr, ok && r.addr != nil
}

// foreignSession returns the route of the session of another stack under sid,
// nil for none.
func (s *sessionRoutes) foreignSession(sid datatype.SessionID) *foreignRoute {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.foreign[sid]
}

// addForeign records r under sid; false when sid has one already.
func (s *sessionRoutes) addForeign(sid datatype.SessionID, r *foreignRoute) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.foreign[sid] != nil {
		return false
	}
	if s.foreign == nil {
		s.foreign = map[datatype.SessionID]*foreignRoute{}
	}
	s.foreign[sid] = r
	return true
}

// removeForeign drops r from under sid and reports whether it was there.
func (s *sessionRoutes) removeForeign(sid datatype.SessionID, r *foreignRoute) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.foreign[sid] != r {
		return false
	}
	delete(s.foreign, sid)
	return true
}

// rangePeers calls f, without the lock, for every session bound at the call and
// its route, until f returns false.
func (s *sessionRoutes) rangePeers(f func(sid datatype.SessionID, addr peerRoute) bool) {
	s.mu.Lock()
	bound := maps.Clone(s.bound)
	s.mu.Unlock()
	for sid, r := range bound {
		if !f(sid, r.addr) {
			return
		}
	}
}

// forget drops sid's route and owner without touching a connection's
// count: its connection dropped ([Bridge.evictSession]).
func (s *sessionRoutes) forget(sid datatype.SessionID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.bound, sid)
}

// routeFor returns the reply route for a message that arrived on c:
// the peer's [udpRoute] for the UDP adapter, the connection's one
// *connRoute otherwise. A nil connection or UDP peer address yields nil.
func (s *sessionRoutes) routeFor(c transport.Conn) peerRoute {
	if c == nil {
		return nil
	}
	if u, ok := c.(*udp.Conn); ok {
		if u == nil {
			return nil
		}
		return routeOf(u.Addr())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.conns[c]
	if r == nil {
		r = &connRoute{conn: c}
		if s.conns == nil {
			s.conns = map[transport.Conn]*connRoute{}
		}
		s.conns[c] = r
	}
	return r
}

// bind records dst as the route of secure session sid,
// called for every message with a new counter that authenticated under
// it. The UDP path keeps its rule — the source address of the newest such
// message wins, connectedhomeip's rule; matter.js adopts the address only
// of a message that opens a new exchange (ExchangeManager.ts:474-480 at
// effbe2151; by_design BD-chip-SessionRouteByNewCounter). A session is
// never moved
// between transports or connections: matter.js replaces a session's
// channel only when both the old and the new one are UDP
// (MessageChannel.ts:155-164 at effbe2151), so a session first seen on a TCP
// connection stays bound to it, and one first seen over UDP stays on
// UDP. The binding is what the connection's drop evicts
// (ExchangeManager.ts:708-722 #sessionsOnChannel at effbe2151).
//
// "The same session" is the session object, not the id: an id is
// reused once its session is gone, and the new session binds afresh
// even where a teardown path left the old entry behind.
//
// sess is the session object sid names now (nil: unknown), now the
// current time; the returned route, when not nil, is a connection whose
// last session went, for the caller to close outside the lock.
func (s *sessionRoutes) bind(sid datatype.SessionID, dst peerRoute, sess *channel.Session, now time.Time) (closeConn *connRoute) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, loaded := s.bound[sid]
	moves := connectionOf(prev.addr) != nil || connectionOf(dst) != nil
	if loaded && moves && prev.addr != dst && sess != nil && prev.owner == sess {
		return nil
	}
	next := boundRoute{addr: dst, owner: sess}
	if sess == nil {
		next.owner = prev.owner
	}
	if s.bound == nil {
		s.bound = map[datatype.SessionID]boundRoute{}
	}
	s.bound[sid] = next
	noteSessionTraffic(dst)
	if loaded && prev.addr == dst {
		return nil
	}
	if r := connectionOf(dst); r != nil {
		r.sessions++
	}
	// The entry overwritten here was left behind by a teardown that
	// never reached unbindSessionRoute: its session is gone, so it
	// leaves the count of its connection.
	if r := connectionOf(prev.addr); r != nil {
		return s.releaseLocked(r, now)
	}
	return nil
}

// unbind forgets the route of secure session sid, which is
// closing or closed. When the route is a connection and sid was the last
// session bound to it, the connection is closed, as matter.js
// closes it (packages/protocol/src/protocol/ExchangeManager.ts:748-755 at
// effbe2151, #closeTcpChannelIfLastSession, scheduled from #deleteSession
// ExchangeManager.ts:770-788 for every session whose transport channel is TCP).
// matter.js recounts the live sessions on the channel (#sessionsOnChannel,
// ExchangeManager.ts:708-722); the bridge keeps the count
// on the route instead. The 10 s first-message timer of the listener is
// not involved: it covers only a connection that never carried a message.
//
// The returned route, when not nil, is the connection to close outside
// the lock.
func (s *sessionRoutes) unbind(sid datatype.SessionID, now time.Time) (closeConn *connRoute) {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.bound[sid]
	delete(s.bound, sid)
	if r := connectionOf(was.addr); r != nil {
		return s.releaseLocked(r, now)
	}
	return nil
}

// releaseLocked takes one session off r's count and returns r
// when that was the last one and no handshake is in flight on it, nil
// otherwise. The caller holds s.mu.
//
// matter.js counts the unsecured sessions on the channel with the secure
// ones (ExchangeManager.ts:708-722 at effbe2151 #sessionsOnChannel, both
// loops at :718-719), so #closeTcpChannelIfLastSession (:748-755) keeps a
// connection that carries a handshake. A handshake's own end closes
// nothing: only a secure session's removal schedules the check
// (#deleteSession :770-788; #addSession :757-768 observes NodeSessions
// only).
//
// A connection kept for its handshake carries no session any more: the
// connection is told ([sessionsEndedNoter]), so the replies the bridge
// sends to a peer's unsecured handshake frames do not keep its place at
// the TCP listener's bound (R3-bound-3402).
func (s *sessionRoutes) releaseLocked(r *connRoute, now time.Time) *connRoute {
	r.sessions--
	if r.sessions > 0 {
		return nil
	}
	r.sessions = 0
	if r.liveHandshakesLocked(now) > 0 {
		if n, ok := r.conn.(sessionsEndedNoter); ok {
			n.NoteSessionsEnded()
		}
		return nil
	}
	return r
}

// hold records a PASE (pase) or CASE handshake key starting over
// src. Only a connection is held; over UDP there is nothing to keep open.
func (s *sessionRoutes) hold(src peerRoute, key HandshakeKey, pase bool, now time.Time) {
	r := connectionOf(src)
	if r == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, held := r.handshakes[key.ExchangeID]; held {
		return // a retransmitted first message: the handshake already counts
	}
	if r.handshakes == nil {
		r.handshakes = make(map[datatype.ExchangeID]handshakeHold)
	}
	r.handshakes[key.ExchangeID] = handshakeHold{pase: pase, initiator: key.InitiatorNodeID, since: now}
}

// release ends the hold of the handshake key over src: a hold on
// key's exchange id of another initiator stays, so a message sent under
// another source node id ends no handshake's hold (review II,
// R2-P6-sec-0304, N3-fixrrdev-2). It never closes the connection — see
// [sessionRoutes.releaseLocked].
func (s *sessionRoutes) release(src peerRoute, key HandshakeKey) {
	r := connectionOf(src)
	if r == nil {
		return
	}
	s.mu.Lock()
	if h, held := r.handshakes[key.ExchangeID]; held && h.initiator == key.InitiatorNodeID {
		delete(r.handshakes, key.ExchangeID)
	}
	s.mu.Unlock()
}

// releaseCASEEverywhere ends the hold of the CASE handshake key on
// every connection — its per-exchange state was evicted. A hold of another
// initiator on the same exchange id stays: exchange ids are the
// initiator's choice ([HandshakeKey]).
func (s *sessionRoutes) releaseCASEEverywhere(key HandshakeKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.conns {
		if h, held := r.handshakes[key.ExchangeID]; held && !h.pase && h.initiator == key.InitiatorNodeID {
			delete(r.handshakes, key.ExchangeID)
		}
	}
}

// evictedSession is a session whose connection dropped, with the route it was
// bound to.
type evictedSession struct {
	id    datatype.SessionID
	route *connRoute
}

// evict forgets the route of connection c and returns the sessions bound
// to it ([Bridge.evictConn]).
func (s *sessionRoutes) evict(c transport.Conn) []evictedSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, c)
	var out []evictedSession
	for sid, bound := range s.bound {
		if r := connectionOf(bound.addr); r != nil && r.conn == c {
			out = append(out, evictedSession{id: sid, route: r})
		}
	}
	return out
}

// connRouteOf returns the route of connection c, nil when it has none.
func (s *sessionRoutes) connRouteOf(c transport.Conn) *connRoute {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[c]
}

// connPASEState reports whether a secure session is bound to c and
// whether a PASE handshake is in flight on it, at now
// ([Bridge.connPASEState]).
func (s *sessionRoutes) connPASEState(c transport.Conn, now time.Time) (session, pase bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.conns[c]
	if r == nil {
		return false, false
	}
	r.liveHandshakesLocked(now)
	for _, h := range r.handshakes {
		if h.pase {
			pase = true
			break
		}
	}
	return r.sessions > 0, pase
}

// connHasSecureSession reports whether a secure session is bound to c.
func (s *sessionRoutes) connHasSecureSession(c transport.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.conns[c]
	return r != nil && r.sessions > 0
}
