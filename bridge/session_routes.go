// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"net"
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
	// peerAddrs remembers the last authenticated UDP source
	// address per secure session (sessionID → *net.UDPAddr), fed by
	// the receive pipeline for every datagram with a new message counter
	// that decrypts under the session. The outbound CloseSession sender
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
	peerAddrs sessionMap

	// conns maps each connection a message arrived on (a
	// transport.Conn other than the UDP adapter) to its one reply route,
	// so the sessions bound to it can be found when it drops
	// ([sessionRoutes.evict]).
	conns sync.Map

	// owners remembers, per session id, the session object
	// its peerAddrs entry was bound under, so a reused id is
	// told apart from the session that still holds it
	// ([sessionRoutes.bind]).
	owners sessionMap

	// subscribers are the sessions another stack of the node keeps that
	// peers subscribe on ([Bridge.AddSubscriberSession]), by session id:
	// the *subscriberRoute of each. None of them has a peerAddrs entry.
	subscribers sessionMap

	// mu serialises the session-route bindings with the
	// per-connection session counts and handshake holds they keep
	// ([sessionRoutes.bind], [sessionRoutes.unbind]). It is a leaf lock:
	// nothing of the Bridge and no port is called under it but the two
	// notes to a connection ([sessionTrafficNoter], [sessionsEndedNoter]),
	// which are told in the order the bindings changed.
	mu sync.Mutex
}

// peerAddr returns the route bound to secure session sid.
func (s *sessionRoutes) peerAddr(sid datatype.SessionID) (net.Addr, bool) {
	raw, ok := s.peerAddrs.Load(sid)
	addr, isAddr := raw.(net.Addr)
	return addr, ok && isAddr
}

// subscriber returns the route of the session of another stack under sid,
// nil for none.
func (s *sessionRoutes) subscriber(sid datatype.SessionID) *subscriberRoute {
	raw, _ := s.subscribers.Load(sid)
	r, _ := raw.(*subscriberRoute)
	return r
}

// addSubscriber records r under sid; false when sid has one already.
func (s *sessionRoutes) addSubscriber(sid datatype.SessionID, r *subscriberRoute) bool {
	_, taken := s.subscribers.LoadOrStore(sid, r)
	return !taken
}

// removeSubscriber drops r from under sid and reports whether it was there.
func (s *sessionRoutes) removeSubscriber(sid datatype.SessionID, r *subscriberRoute) bool {
	return s.subscribers.CompareAndDelete(sid, r)
}

// rangePeers calls f for every bound session and its route, until f
// returns false.
func (s *sessionRoutes) rangePeers(f func(sid datatype.SessionID, addr net.Addr) bool) {
	s.peerAddrs.Range(func(sid datatype.SessionID, v any) bool {
		addr, _ := v.(net.Addr)
		return f(sid, addr)
	})
}

// forget drops sid's route and owner without touching a connection's
// count: its connection dropped ([Bridge.evictSession]).
func (s *sessionRoutes) forget(sid datatype.SessionID) {
	s.peerAddrs.Delete(sid)
	s.owners.Delete(sid)
}

// routeFor returns the reply route for a message that arrived on c:
// the peer's address for the UDP adapter, the connection's one
// *connRoute otherwise. A nil connection or UDP peer address yields nil.
func (s *sessionRoutes) routeFor(c transport.Conn) net.Addr {
	if c == nil {
		return nil
	}
	if u, ok := c.(*udp.Conn); ok {
		if u == nil || u.Addr() == nil {
			return nil
		}
		return u.Addr()
	}
	if raw, ok := s.conns.Load(c); ok {
		r, _ := raw.(*connRoute)
		return r
	}
	raw, _ := s.conns.LoadOrStore(c, &connRoute{conn: c})
	r, _ := raw.(*connRoute)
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
func (s *sessionRoutes) bind(sid datatype.SessionID, dst net.Addr, sess *channel.Session, now time.Time) (closeConn *connRoute) {
	s.mu.Lock()
	prev, loaded := s.peerAddrs.Load(sid)
	prevAddr, _ := prev.(net.Addr)
	if loaded {
		moves := isConnRoute(prevAddr) || isConnRoute(dst)
		if moves && prevAddr != dst && sess != nil {
			if owner, ok := s.owners.Load(sid); ok && owner == sess {
				s.mu.Unlock()
				return nil
			}
		}
	}
	s.peerAddrs.Store(sid, dst)
	if sess != nil {
		s.owners.Store(sid, sess)
	}
	noteSessionTraffic(dst)
	if !loaded || prevAddr != dst {
		if r, ok := dst.(*connRoute); ok && r != nil {
			r.sessions++
		}
		// The entry overwritten here was left behind by a teardown that
		// never reached unbindSessionRoute: its session is gone, so it
		// leaves the count of its connection.
		if r, ok := prevAddr.(*connRoute); ok && r != nil {
			closeConn = s.releaseLocked(r, now)
		}
	}
	s.mu.Unlock()
	return closeConn
}

// unbind forgets the route of secure session sid, which is
// closing or closed. When the route is a connection and sid was the last
// session bound to it, the connection is closed — a port of
// matter.js ExchangeManager.ts:748-755 at effbe2151
// #closeTcpChannelIfLastSession, scheduled from :770-788 #deleteSession
// for every session whose transport channel is TCP. matter.js recounts the
// live sessions on the channel (#sessionsOnChannel, :708-722); the bridge
// keeps the count
// on the route instead. The 10 s first-message timer of the listener is
// not involved: it covers only a connection that never carried a message.
//
// The returned route, when not nil, is the connection to close outside
// the lock.
func (s *sessionRoutes) unbind(sid datatype.SessionID, now time.Time) (closeConn *connRoute) {
	s.mu.Lock()
	raw, loaded := s.peerAddrs.LoadAndDelete(sid)
	s.owners.Delete(sid)
	if r, ok := raw.(*connRoute); loaded && ok && r != nil {
		closeConn = s.releaseLocked(r, now)
	}
	s.mu.Unlock()
	return closeConn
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
func (s *sessionRoutes) hold(src net.Addr, key HandshakeKey, pase bool, now time.Time) {
	r, ok := src.(*connRoute)
	if !ok || r == nil || r.conn == nil {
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
func (s *sessionRoutes) release(src net.Addr, key HandshakeKey) {
	r, ok := src.(*connRoute)
	if !ok || r == nil {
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
	s.conns.Range(func(_, v any) bool {
		r, ok := v.(*connRoute)
		if !ok || r == nil {
			return true
		}
		s.mu.Lock()
		if h, held := r.handshakes[key.ExchangeID]; held && !h.pase && h.initiator == key.InitiatorNodeID {
			delete(r.handshakes, key.ExchangeID)
		}
		s.mu.Unlock()
		return true
	})
}

// evict forgets the route of connection c and returns the sessions bound
// to it with their routes ([Bridge.evictConn]).
func (s *sessionRoutes) evict(c transport.Conn) (sids []datatype.SessionID, routes []*connRoute) {
	s.conns.Delete(c)
	s.peerAddrs.Range(func(sid datatype.SessionID, v any) bool {
		r, ok := v.(*connRoute)
		if ok && r != nil && r.conn == c {
			sids = append(sids, sid)
			routes = append(routes, r)
		}
		return true
	})
	return sids, routes
}

// connRouteOf returns the route of connection c, nil when it has none.
func (s *sessionRoutes) connRouteOf(c transport.Conn) *connRoute {
	raw, ok := s.conns.Load(c)
	if !ok {
		return nil
	}
	r, _ := raw.(*connRoute)
	return r
}

// connPASEState reports whether a secure session is bound to c and
// whether a PASE handshake is in flight on it, at now
// ([Bridge.connPASEState]).
func (s *sessionRoutes) connPASEState(c transport.Conn, now time.Time) (session, pase bool) {
	r := s.connRouteOf(c)
	if r == nil {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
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
	r := s.connRouteOf(c)
	if r == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return r.sessions > 0
}
