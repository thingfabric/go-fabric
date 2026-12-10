// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/tcp"
	"thingfabric.dev/go-fabric/transport/udp"
)

// The receive and reply paths are transport-neutral: a message arrives
// on a [transport.Conn] and every reply goes back on the same one.
//
// Inside the bridge the reply route is a net.Addr, for one reason: the
// UDP path keeps its *net.UDPAddr exactly as before — it is the UDP
// adapter's short form, sent through the bridge's own listener — so the
// wire behaviour over UDP does not move and the existing tests keep
// driving it with a plain address. A connection-oriented transport
// (TCP) is carried as a *connRoute, one per connection, so the route's
// identity is the connection's: a session bound to it can be found again
// when the connection drops.

// ErrGroupOverReliable reports a group message that arrived over TCP.
// Group messages are multicast UDP only.
var ErrGroupOverReliable = errors.New("bridge: group message over a reliable connection")

// errNoRoute is returned when a reply has nowhere to go.
var errNoRoute = errors.New("bridge: no route to the peer")

// connRoute is the reply route over a connection-oriented transport.
type connRoute struct {
	conn transport.Conn
	// sessions counts the secure sessions bound to the connection:
	// bindSessionRoute adds one when a session first binds to it,
	// unbindSessionRoute takes it away again; at zero the connection is
	// closed. Guarded by Bridge.routeBindMu.
	sessions int
	// handshakes holds the PASE / CASE handshakes in flight on the
	// connection, by exchange id: from PBKDFParamRequest / Sigma1 until
	// the secure session it established binds to the connection, it
	// fails, or its exchange ends. A connection with a handshake in
	// flight is not closed when its last secure session goes. Guarded by
	// Bridge.routeBindMu.
	handshakes map[datatype.ExchangeID]handshakeHold
}

// handshakeHold is one handshake in flight on a connection.
type handshakeHold struct {
	pase bool
	// initiator is the handshake's initiator node id ([HandshakeKey]): an
	// eviction of another initiator's handshake on the same exchange id
	// leaves this hold ([Bridge.releaseCASEHandshakeEverywhere]).
	initiator datatype.NodeID
	since     time.Time
}

// Network names the transport of the connection's peer address
// ([connNetwork]).
func (r *connRoute) Network() string { return connNetwork(r.conn) }

// String names the connection for the log.
func (r *connRoute) String() string {
	if s, ok := r.conn.(fmt.Stringer); ok {
		return s.String()
	}
	if c := r.conn; c != nil && c.Remote() != nil {
		return c.Remote().Network() + "://" + c.Remote().String()
	}
	return "conn://?"
}

// connNetwork names the transport of c's peer address as
// [net.Addr.Network] does — "tcp" for a TCP connection — and "" for no
// connection or one without a peer address. "" is no transport the
// callers single out: such a route carries no Large Messages
// ([routeCarriesLargeMessages]) and is not held to the TCP size limit
// ([Bridge.connMessageLimit]), and nothing on it dereferences a nil
// address.
func connNetwork(c transport.Conn) string {
	if c == nil {
		return ""
	}
	remote := c.Remote()
	if remote == nil {
		return ""
	}
	return remote.Network()
}

// routeFor returns the reply route for a message that arrived on c:
// the peer's address for the UDP adapter, the connection's one
// *connRoute otherwise. A nil connection or UDP peer address yields nil.
func (b *Bridge) routeFor(c transport.Conn) net.Addr {
	if c == nil {
		return nil
	}
	if u, ok := c.(*udp.Conn); ok {
		if u == nil || u.Addr() == nil {
			return nil
		}
		return u.Addr()
	}
	if raw, ok := b.connRoutes.Load(c); ok {
		r, _ := raw.(*connRoute)
		return r
	}
	raw, _ := b.connRoutes.LoadOrStore(c, &connRoute{conn: c})
	r, _ := raw.(*connRoute)
	return r
}

// routeCarriesLargeMessages reports whether a session on route carries
// Large Messages: a route over a reliable TCP connection does; a UDP
// address, a BTP (BLE) connection and no route do not. The test is the one
// [Bridge.connMessageLimit] makes for TCP.
func routeCarriesLargeMessages(route net.Addr) bool {
	r, ok := route.(*connRoute)
	if !ok || r == nil || r.conn == nil || !r.conn.Reliable() {
		return false
	}
	return connNetwork(r.conn) == "tcp"
}

// isNilRoute reports whether dst names no peer — nil, or a typed nil
// held in the interface (a nil *net.UDPAddr a caller passed through).
func isNilRoute(dst net.Addr) bool {
	switch d := dst.(type) {
	case nil:
		return true
	case *net.UDPAddr:
		return d == nil
	case *connRoute:
		return d == nil || d.conn == nil
	default:
		return false
	}
}

// udpAddrOf is dst as a UDP peer address, nil for a connection. Group
// messages are multicast UDP only; receive drops one that arrived on a
// connection before it reaches the group path.
func udpAddrOf(dst net.Addr) *net.UDPAddr {
	u, _ := dst.(*net.UDPAddr)
	return u
}

// isConnRoute reports whether dst is a connection rather than a UDP
// peer address — a reply on it needs no UDP listener.
func isConnRoute(dst net.Addr) bool {
	r, ok := dst.(*connRoute)
	return ok && r != nil && r.conn != nil
}

// routeUsesMRP reports whether MRP runs for traffic on dst: not over a
// reliable connection (transport/mrp UsesMRP; matter.js
// Session.ts:355-356). Every unicast session supports MRP, so the
// channel alone decides.
func routeUsesMRP(dst net.Addr) bool {
	reliable := false
	if r, ok := dst.(*connRoute); ok && r != nil && r.conn != nil {
		reliable = r.conn.Reliable()
	}
	return mrp.UsesMRP(true, reliable)
}

// sendVia ships datagram to dst: on its connection for a *connRoute,
// through listener for a UDP peer address. The listener is the caller's
// snapshot of b.listener, taken under b.mu like before.
func sendVia(listener *udp.Listener, dst net.Addr, datagram []byte) error {
	switch d := dst.(type) {
	case *connRoute:
		if d == nil || d.conn == nil {
			return errNoRoute
		}
		return d.conn.Send(datagram)
	case *net.UDPAddr:
		if d == nil {
			return errNoRoute
		}
		if listener == nil {
			return fmt.Errorf("%w: listener nil", errNoRoute)
		}
		return listener.Send(d, datagram)
	default:
		return fmt.Errorf("%w: %T", errNoRoute, dst)
	}
}

// bindSessionRoute records dst as the route of secure session sid,
// called for every message with a new counter that authenticated under
// it. The UDP path keeps its rule — the source address of the newest such
// message wins, connectedhomeip's rule; matter.js adopts the address only
// of a message that opens a new exchange (ExchangeManager.ts:474-480 at
// db91886c; by_design BD-chip-SessionRouteByNewCounter). A session is
// never moved
// between transports or connections: matter.js replaces a session's
// channel only when both the old and the new one are UDP
// (MessageChannel.ts:155-164 at db91886c), so a session first seen on a TCP
// connection stays bound to it, and one first seen over UDP stays on
// UDP. The binding is what the connection's drop evicts
// (ExchangeManager.ts:708-722 #sessionsOnChannel at db91886c).
//
// "The same session" is the session object, not the id: an id is
// reused once its session is gone, and the new session binds afresh
// even where a teardown path left the old entry behind.
func (b *Bridge) bindSessionRoute(sid datatype.SessionID, dst net.Addr) {
	b.mu.RLock()
	lookup := b.sessions
	b.mu.RUnlock()
	var sess *channel.Session
	if lookup != nil {
		sess, _ = lookup.Lookup(sid)
	}
	b.routeBindMu.Lock()
	prev, loaded := b.sessionPeerAddrs.Load(sid)
	prevAddr, _ := prev.(net.Addr)
	if loaded {
		moves := isConnRoute(prevAddr) || isConnRoute(dst)
		if moves && prevAddr != dst && sess != nil {
			if owner, ok := b.sessionRouteOwners.Load(sid); ok && owner == sess {
				b.routeBindMu.Unlock()
				return
			}
		}
	}
	b.sessionPeerAddrs.Store(sid, dst)
	if sess != nil {
		b.sessionRouteOwners.Store(sid, sess)
	}
	noteSessionTraffic(dst)
	var closeConn *connRoute
	if !loaded || prevAddr != dst {
		if r, ok := dst.(*connRoute); ok && r != nil {
			r.sessions++
		}
		// The entry overwritten here was left behind by a teardown that
		// never reached unbindSessionRoute: its session is gone, so it
		// leaves the count of its connection.
		if r, ok := prevAddr.(*connRoute); ok && r != nil {
			closeConn = b.releaseConnRouteLocked(r)
		}
	}
	b.routeBindMu.Unlock()
	b.closeConnRoute(closeConn)
}

// sessionTrafficNoter is the capability of a connection whose listener
// measures idleness by the host's notes of session traffic
// (transport/tcp Conn.NoteSessionTraffic).
type sessionTrafficNoter interface {
	NoteSessionTraffic()
}

// noteSessionTraffic tells the connection behind route, when it takes the
// note, that it just carried a secure session's message: every
// authenticated message with a new counter binds its session's route
// ([Bridge.bindSessionRoute]), and so does a session's establishment. The
// TCP listener then keeps the connection's place at its bound by these
// messages, not by any frame a peer sends (review II, N3-finnet-4).
func noteSessionTraffic(route net.Addr) {
	if r, ok := route.(*connRoute); ok && r != nil {
		if n, ok := r.conn.(sessionTrafficNoter); ok {
			n.NoteSessionTraffic()
		}
	}
}

// unbindSessionRoute forgets the route of secure session sid, which is
// closing or closed. When the route is a connection and sid was the last
// session bound to it, the connection is closed — the Go translation of
// matter.js ExchangeManager.ts:748-755 at b25ed960
// #closeTcpChannelIfLastSession, scheduled from :770-788 #deleteSession
// for every session whose transport channel is TCP. matter.js recounts the
// live sessions on the channel (#sessionsOnChannel, :708-722); the bridge
// keeps the count
// on the route instead. The 10 s first-message timer of the listener is
// not involved: it covers only a connection that never carried a message.
func (b *Bridge) unbindSessionRoute(sid datatype.SessionID) {
	b.routeBindMu.Lock()
	raw, loaded := b.sessionPeerAddrs.LoadAndDelete(sid)
	b.sessionRouteOwners.Delete(sid)
	var closeConn *connRoute
	if r, ok := raw.(*connRoute); loaded && ok && r != nil {
		closeConn = b.releaseConnRouteLocked(r)
	}
	b.routeBindMu.Unlock()
	b.closeConnRoute(closeConn)
}

// releaseConnRouteLocked takes one session off r's count and returns r
// when that was the last one and no handshake is in flight on it, nil
// otherwise. The caller holds b.routeBindMu.
//
// matter.js counts the unsecured sessions on the channel with the secure
// ones (ExchangeManager.ts:708-722 at b25ed960 #sessionsOnChannel, both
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
func (b *Bridge) releaseConnRouteLocked(r *connRoute) *connRoute {
	r.sessions--
	if r.sessions > 0 {
		return nil
	}
	r.sessions = 0
	if r.liveHandshakesLocked(b.clk().Now()) > 0 {
		if n, ok := r.conn.(sessionsEndedNoter); ok {
			n.NoteSessionsEnded()
		}
		return nil
	}
	return r
}

// sessionsEndedNoter is the capability of a connection whose listener
// counts what is sent on it as session traffic until told that its last
// session ended (transport/tcp Conn.NoteSessionsEnded).
type sessionsEndedNoter interface {
	NoteSessionsEnded()
}

// liveHandshakesLocked counts the handshakes in flight on r, dropping a
// PASE hold older than [pasePairingTimeout], the bound after which the
// single-active-PASE claim expires too (matter.js PaseServer.ts:33
// PASE_PAIRING_TIMEOUT). A CASE hold ends with its handshake — at the
// latest at its record's deadline ([Bridge.sigma1DeadlineExpired]) — or with
// the per-exchange CASE state's eviction ([Bridge.ForgetSigma1Replied]). The
// caller holds b.routeBindMu.
func (r *connRoute) liveHandshakesLocked(now time.Time) int {
	for xid, h := range r.handshakes {
		if h.pase && now.Sub(h.since) > pasePairingTimeout {
			delete(r.handshakes, xid)
		}
	}
	return len(r.handshakes)
}

// holdHandshake records a PASE (pase) or CASE handshake key starting over
// src. Only a connection is held; over UDP there is nothing to keep open.
func (b *Bridge) holdHandshake(src net.Addr, key HandshakeKey, pase bool) {
	r, ok := src.(*connRoute)
	if !ok || r == nil || r.conn == nil {
		return
	}
	b.routeBindMu.Lock()
	defer b.routeBindMu.Unlock()
	if _, held := r.handshakes[key.ExchangeID]; held {
		return // a retransmitted first message: the handshake already counts
	}
	if r.handshakes == nil {
		r.handshakes = make(map[datatype.ExchangeID]handshakeHold)
	}
	r.handshakes[key.ExchangeID] = handshakeHold{pase: pase, initiator: key.InitiatorNodeID, since: b.clk().Now()}
}

// releaseHandshake ends the hold of the handshake key over src: a hold on
// key's exchange id of another initiator stays, so a message sent under
// another source node id ends no handshake's hold (review II,
// R2-P6-sec-0304, N3-fixrrdev-2). It never closes the connection — see
// [Bridge.releaseConnRouteLocked].
func (b *Bridge) releaseHandshake(src net.Addr, key HandshakeKey) {
	r, ok := src.(*connRoute)
	if !ok || r == nil {
		return
	}
	b.routeBindMu.Lock()
	if h, held := r.handshakes[key.ExchangeID]; held && h.initiator == key.InitiatorNodeID {
		delete(r.handshakes, key.ExchangeID)
	}
	b.routeBindMu.Unlock()
}

// releaseCASEHandshakeEverywhere ends the hold of the CASE handshake key on
// every connection — its per-exchange state was evicted. A hold of another
// initiator on the same exchange id stays: exchange ids are the
// initiator's choice ([HandshakeKey]).
func (b *Bridge) releaseCASEHandshakeEverywhere(key HandshakeKey) {
	b.connRoutes.Range(func(_, v any) bool {
		r, ok := v.(*connRoute)
		if !ok || r == nil {
			return true
		}
		b.routeBindMu.Lock()
		if h, held := r.handshakes[key.ExchangeID]; held && !h.pase && h.initiator == key.InitiatorNodeID {
			delete(r.handshakes, key.ExchangeID)
		}
		b.routeBindMu.Unlock()
		return true
	})
}

// establishedSessionReporter is the optional capability of a PASE or CASE
// handler to name the secure session its handshake established
// ([PaseAdapter], [CaseAdapter]).
type establishedSessionReporter interface {
	establishedSession() (sessionID datatype.SessionID, ok bool)
}

// settleHandshake follows one handshake step on exchangeID over src — the
// handler h's answer (reply) or its error — and ends the
// handshake's hold on a connection when the step ended the handshake. A
// session it established is bound to the connection first, as matter.js
// creates the secure session on the channel the handshake ran on
// (`createSecureSession({ channel, … })`, CaseServer.ts:175-176 resume,
// :316-317 Sigma3; PaseServer.ts:184-185) before the unsecured session
// is closed in the handler's finally (CaseServer.ts:94-98,
// PaseServer.ts:111-118): the connection is then held by the session
// itself, before its first authenticated message. A replayed step (the handler's state rejects it)
// leaves the original handshake running.
//
// Over UDP the established session is bound to the handshake's source
// address the same way, so a session that has not carried an
// authenticated message yet still has an address for its CloseSession on
// fabric removal or NOC rotation; the session's first authenticated
// message rebinds it as before (receive.go). Only a connection is held.
func (b *Bridge) settleHandshake(src net.Addr, key HandshakeKey, h any, reply mrp.HandshakeReply, err error) {
	if !isConnRoute(src) {
		if src != nil && err == nil && establishedBy(reply) {
			b.bindEstablishedSession(src, h)
		}
		return
	}
	switch {
	case err != nil:
		if errors.Is(err, spake2.ErrSessionState) || errors.Is(err, sigma.ErrSessionState) {
			return
		}
	case reply.Opcode == mrp.SCOpcodeSigma2Resume:
		b.bindEstablishedSession(src, h)
	case reply.Opcode == mrp.SCOpcodeStatusReport:
		if r, ok := mrp.DecodeStatusReport(reply.Payload); ok && r.General == mrp.GeneralStatusSuccess {
			b.bindEstablishedSession(src, h)
		}
	default:
		return // PBKDFParamResponse, Pake2, Sigma2: the handshake goes on
	}
	b.releaseHandshake(src, key)
}

// establishedBy reports whether a handshake reply establishes the session:
// a Sigma2Resume, or a success StatusReport (after Sigma3 or Pake3).
func establishedBy(reply mrp.HandshakeReply) bool {
	switch reply.Opcode {
	case mrp.SCOpcodeSigma2Resume:
		return true
	case mrp.SCOpcodeStatusReport:
		r, ok := mrp.DecodeStatusReport(reply.Payload)
		return ok && r.General == mrp.GeneralStatusSuccess
	default:
		return false
	}
}

// bindEstablishedSession binds the secure session handler h established
// to src, when h names it.
func (b *Bridge) bindEstablishedSession(src net.Addr, h any) {
	rep, ok := h.(establishedSessionReporter)
	if !ok {
		return
	}
	if sid, ok := rep.establishedSession(); ok && sid != 0 {
		b.bindSessionRoute(sid, src)
		b.recordSessionsOpen()
	}
}

// closeConnRoute closes r's connection, whose last session went; nil is
// a no-op. The connection's own close then runs the drop path
// (handleTCPClose → evictConn), which finds nothing bound any more and
// forgets the route.
//
// Only a TCP connection is closed: matter.js schedules the check for a
// session whose transport channel is TCP (ExchangeManager.ts:779-784 at
// db91886c), so a BLE connection stays when its PASE session goes — it
// ends with the central or with the node leaving the radio.
//
//nolint:contextcheck // tcp.Conn.Close waits for nothing and ignores its ctx (transport/tcp/conn.go:293); a caller's ctx threaded through the session-teardown paths would bound nothing
func (b *Bridge) closeConnRoute(r *connRoute) {
	if r == nil || r.conn == nil {
		return
	}
	c, isTCP := r.conn.(*tcp.Conn)
	if !isTCP {
		return
	}
	b.logger.Info("matter.tcp.close_last_session", slog.String("conn", r.String()))
	// A tcp.Conn's Close waits for nothing, so no bound is needed; it
	// may run on the connection's own handler.
	_ = c.Close(context.Background())
}

// ReapExemptionSetter is the optional capability of a [SessionRegistry]
// with an idle reaper to ask before it reaps a session
// (secure/operational Manager.SetReapExemption).
// [Bridge.AttachSessionRegistry] sets it to spare a session that carries a
// live subscription; a registry without it reaps such a session too.
type ReapExemptionSetter interface {
	SetReapExemption(fn func(sessionID datatype.SessionID) bool)
}

// wireReapExemption hands reg, when it has an idle reaper, the bridge's
// answer to whether a session may be reaped: not while it carries a live
// subscription ([Bridge.sessionHoldsSubscription]). Called from
// [Bridge.AttachSessionRegistry] beside the registry's other reverse hooks
// (review II, R2-P2-sess-02, owner decision 43).
func (b *Bridge) wireReapExemption(reg SessionRegistry) {
	if setter, ok := reg.(ReapExemptionSetter); ok {
		setter.SetReapExemption(b.sessionHoldsSubscription)
	}
}

// sessionHoldsSubscription reports whether sessionID carries a live
// subscription — the idle reaper spares such a session: a subscriber's
// MinIntervalFloor can hold back every report, and with them the
// session's only traffic, beyond the reaper's idle timeout. The
// subscription's own liveness (its report sends failing, the peer's MRP
// exhaustion) ends a session whose peer is gone, and the reaper takes it
// once its last subscription has closed.
func (b *Bridge) sessionHoldsSubscription(sessionID datatype.SessionID) bool {
	m := b.subscriptionManagerLocked()
	if m == nil {
		return false
	}
	return m.CountBySession()[sessionID] > 0
}

// SessionClosed tells the bridge that secure session sessionID is gone.
// [Bridge.AttachSessionRegistry] registers it as an observer of the
// registry's closes ([SessionCloseObservable],
// operational.Manager.OnSessionClose), so every close path reaches
// it: CloseSession, fabric removal, NOC rotation, the idle reaper, a
// peer-loss eviction. The bridge ends the session's chunk waits and its
// open chunked writes, drops its outbound reliable entries, timed
// deadlines, exchange reply routes and ack obligations
// ([Bridge.purgeSessionState]), forgets the session's route and closes a TCP
// connection whose last session this was (unbindSessionRoute;
// matter.js ExchangeManager.ts:748-755 at db91886c). Calling it for a session the
// bridge never routed, or twice, is a no-op.
func (b *Bridge) SessionClosed(sessionID datatype.SessionID) {
	// A revoked PASE session that closed another way than its deferred
	// close ([Bridge.closePASESessionsOnRevoke]) has nothing left to close.
	b.dropPASEClose(sessionID)
	b.forgetSessionTurns(sessionID)
	b.purgeSessionState(sessionID)
	b.unbindSessionRoute(sessionID)
	b.recordSessionsOpen()
}

// purgeSessionState drops everything the bridge holds for the secure
// session sessionID but its route: every close path calls it —
// [Bridge.SessionClosed], which the registry's close hook reaches for
// every close, and [Bridge.evictSession], which runs before it — so no
// table keeps an entry of a closed session until its own sweep. It is
// idempotent. Review II, R2-P2-sess-06 and R2-P2-sess-10 (S-21).
func (b *Bridge) purgeSessionState(sessionID datatype.SessionID) {
	// A handler waiting for the session's answer to a chunk stops now,
	// not at its timer (review II, R2-P1-req2-01).
	b.endSessionChunkWaits(sessionID)
	// Its open chunked writes end and release their holds (review II,
	// R2-P1-dr-req-02).
	b.routing.dropSessionWriteTxs(sessionID)
	// Its exchanges die with it, so no timed deadline it registered can
	// be consumed.
	b.routing.dropSessionTimedDeadlines(sessionID)
	// The exchanges a peer opened for BDX and the ones this node opened
	// end with it; a later session given its id inherits none (review II,
	// R2-P6-sec-0302).
	b.endSessionExchanges(sessionID)
	b.mu.RLock()
	outbound, tracker := b.outboundReliable, b.ackTracker
	b.mu.RUnlock()
	// Nothing it sent is retransmitted on the closed session's keys, and
	// no handshake reply still names it as the session it installed.
	outbound.DropSession(sessionID)
	outbound.forgetInstalled(sessionID)
	b.dropSessionReplyRoutes(tracker, sessionID)
}

// dropSessionReplyRoutes deletes the exchange reply routes of sessionID
// and discharges the ack obligations they route, under
// exchangeRouting.ackRouteMu — the mutex that orders a route's store with
// its obligation ([Bridge.owedInboundAck]), so an arrival racing the purge
// is either dropped whole or stores both afterwards. tracker may be nil
// (no MRP wired): the routes still go.
func (b *Bridge) dropSessionReplyRoutes(tracker *mrp.AckTracker, sessionID datatype.SessionID) {
	b.routing.ackRouteMu.Lock()
	defer b.routing.ackRouteMu.Unlock()
	b.routing.exchangeSrcs.Range(func(k, _ any) bool {
		key, ok := k.(mrp.ExchangeKey)
		if !ok || key.SessionID != sessionID {
			return true
		}
		if tracker != nil {
			tracker.Discharge(key.SessionID, key.ExchangeID, key.Initiator)
		}
		b.routing.exchangeSrcs.Delete(k)
		return true
	})
}

// receive is the transport-neutral receive entry: buf is one complete
// Matter message, c the connection it arrived on, which every reply
// goes back to.
func (b *Bridge) receive(ctx context.Context, buf []byte, c transport.Conn) error {
	route := b.routeFor(c)
	if isConnRoute(route) {
		if isGroupDatagram(buf) {
			b.logger.Debug("matter.tcp.rx.group_dropped", slog.String("conn", route.String()))
			return ErrGroupOverReliable
		}
		// An unsecured (PASE / CASE handshake) message is served on the
		// connection like any other: matter.js creates the unsecured
		// session for an inbound message from whatever channel carried it
		// (ExchangeManager.ts:324-327 at db91886c `createUnsecuredSession({
		// channel, initiatorNodeId })`), and its secure-channel servers never ask
		// which transport they run on. Replies go back on the connection
		// (sendVia) without MRP (routeUsesMRP). The handshake holds the
		// connection open while it runs (holdHandshake, settleHandshake),
		// as matter.js counts the unsecured session on the channel
		// (ExchangeManager.ts:708-722 at db91886c).
	}
	return b.dispatch(ctx, buf, route)
}

// handleTCPMessage is the TCP listener's handler: the dispatch context
// carries the release of the connection's turn, as the ordered UDP
// handler's carries the session's (session_order.go).
func (b *Bridge) handleTCPMessage(c *tcp.Conn, msg []byte, release func()) {
	ctx := sessionturn.With(b.handlerContext(), release)
	_ = b.receive(ctx, msg, c)
}

// handleTCPClose evicts every session bound to a dropped connection —
// the Go translation of matter.js ExchangeManager.ts:724-740 at b25ed960
// #onConnectionDisconnect, subscribed to the transport's disconnect event
// at :674-683.
//
// It runs when the close begins (the close callback of transport/tcp
// Listener.Serve), while a handler that passed the reader's closed check
// before the close may still be dispatching: matter.js delivers nothing on a closed channel
// (TcpChannel.ts:196-198 at db91886c), but such a handler binds its
// session to the dead connection after the first eviction. So the
// connection's handlers are waited for and the eviction runs once more
// (review II, R2-P6-conc-0306, the TCP half; the BLE receiver's wait is
// the same fence, ble.go connReceiver.wait). The callback runs on the
// listener's own goroutine for the connection, not the reader's, and
// Listener.Close already waits for these handlers, so the wait adds no
// wait to Stop.
func (b *Bridge) handleTCPClose(c *tcp.Conn) {
	b.evictConn(c)
	_ = c.Wait(context.Background())
	b.evictConn(c)
}

// evictConn closes every session bound to c and forgets c's route.
// Returns the evicted session ids. A session is matched by its route's
// connection, not by the route c maps to now: a handler that took the
// route before an earlier eviction forgot it can bind a session to that
// route afterwards. Mirrors matter.js ExchangeManager.ts:707-722 at
// db91886c (#sessionsOnChannel matches a session whose transport channel
// is the connection). Idempotent: a second call evicts only what bound
// since the first.
func (b *Bridge) evictConn(c transport.Conn) []datatype.SessionID {
	b.connRoutes.Delete(c)
	var (
		sids   []datatype.SessionID
		routes []*connRoute
	)
	b.sessionPeerAddrs.Range(func(sid datatype.SessionID, v any) bool {
		r, ok := v.(*connRoute)
		if ok && r != nil && r.conn == c {
			sids = append(sids, sid)
			routes = append(routes, r)
		}
		return true
	})
	if len(sids) == 0 {
		return nil
	}
	b.logger.Info("matter.tcp.evict",
		slog.String("conn", routes[0].String()),
		slog.Int("sessions", len(sids)))
	for i, sid := range sids {
		// One line per evicted session, as matter.js
		// packages/protocol/src/protocol/ExchangeManager.ts:729 at
		// db91886c logs per session.
		b.logger.Debug("matter.tcp.evict.session",
			slog.String("conn", routes[i].String()),
			slog.Int("session_id", int(sid)))
		b.evictSession(sid, routes[i])
	}
	return sids
}

// evictSession force-closes one session after its connection dropped:
// first its exchanges, then the session itself without a CloseSession
// farewell (the peer is lost), which cascades to its subscriptions
// through the registry's close hook. Mirrors matter.js
// ExchangeManager.ts:731-738 at b25ed960 (close every exchange, then
// Session.initiateForceClose, Session.ts:331-344, which closes the
// subscriptions and does not notify the peer — NodeSession.ts:450-453
// marks it lost, and :490 sends no farewell to a lost peer).
func (b *Bridge) evictSession(sid datatype.SessionID, route *connRoute) {
	// Exchanges: a chunked report waiting for its StatusResponse on the
	// dead connection is released now rather than at its timeout, and
	// the per-exchange reply routes, ack obligations, timed deadlines and
	// reliable entries go with the session (purgeSessionState; the reply
	// routes under ackRouteMu, review II, R2-P2-sess-10).
	b.purgeSessionState(sid)
	b.sessionPeerAddrs.Delete(sid)
	b.sessionRouteOwners.Delete(sid)

	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	if reg == nil {
		b.logger.Debug("matter.tcp.evict.no_registry", slog.Int("session_id", int(sid)))
		return
	}
	// The fabric is read before the close takes the session away.
	detail := b.sessionEventDetail(sid, map[string]string{
		diagevent.DetailPeer:      route.String(),
		diagevent.DetailSessionID: strconv.Itoa(int(sid)),
	})
	// Close is the peer-lost close: no CloseSession echo, subscription
	// cascade through the manager's close hook (secure/operational
	// Manager.Close, NodeSession.ts:319-328 handlePeerClose →
	// initiateForceClose).
	if err := reg.Close(sid); err != nil {
		b.logger.Debug("matter.tcp.evict.miss",
			slog.Int("session_id", int(sid)),
			slog.Any("err", err))
		return
	}
	b.diagRing().Record(diagevent.Event{
		Kind:     diagevent.KindSession,
		Severity: diagevent.SeverityInfo,
		Message:  "A TCP connection dropped; the secure session bound to it was closed.",
		Detail:   detail,
	})
}
