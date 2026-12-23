// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"log/slog"
	"strconv"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// ---------------------------------------------------------------------------
// Graceful secure-session teardown (Secure-Channel CloseSession).
// ---------------------------------------------------------------------------

// stopSessionCloseBudget caps the total time [Bridge.Stop] spends on
// graceful secure-session teardown. Each per-session notification is a
// single best-effort UDP datagram, so the budget is generous — it
// exists so a wedged wire path can never stall daemon shutdown.
const stopSessionCloseBudget = 2500 * time.Millisecond

// SessionRegistry is the bridge-side seam to the operational session
// manager: the session lifecycle actions the Secure-Channel wire path initiates —
// closing a single session on an inbound CloseSession StatusReport, and
// draining every session gracefully at shutdown — the closes the bridge
// observes, the fabric-wide closes a RemoveFabric and an UpdateNOC need,
// and the three session operations commissioning cannot do without.
// Backed by `secure/operational.Manager` via
// [Bridge.AttachSessionRegistry]; tests substitute a fake. The optional
// capabilities a registry may add are their own interfaces:
// [PeerSessionLister],
// [NewestPeerSessionFinder], [PeerActivityReader], [PeerLossOrder],
// [SessionCounter], [GracefulCloseNotifierSetter],
// [ReannounceTriggerSetter], [PASECloseNotifierSetter] and
// [ReapExemptionSetter].
type SessionRegistry interface {
	// Close removes the session and runs the manager's close hooks
	// (subscription cascade). Returns an error when the id is unknown.
	Close(sessionID datatype.SessionID) error
	// CloseAllGraceful notifies every peer (best-effort CloseSession
	// StatusReport via the registry's graceful-close notifier) and
	// closes all sessions. Notifications stop once deadline passes;
	// local teardown always completes. Returns the sessions closed.
	CloseAllGraceful(deadline time.Time) int
	// CloseFabric closes every session of one fabric
	// (operational.Manager.CloseFabric). [Bridge.EmitFabricRemoved]
	// ends a removed fabric's sessions through it; a registry that kept
	// them open would keep answering a controller whose fabric is gone.
	CloseFabric(fabricIndex datatype.FabricIndex)
	// CloseFabricExcept closes every session of one fabric but
	// exceptSessionID (operational.Manager.CloseFabricExcept; 0 keeps
	// none). [Bridge.CloseFabricSessionsExcept] ends the other sessions of
	// a fabric whose NOC UpdateNOC replaced through it.
	CloseFabricExcept(fabricIndex datatype.FabricIndex, exceptSessionID datatype.SessionID)
	SessionCloseObservable
	// AttestationChallengeFor names the attestation challenge of a
	// session (operational.Manager.AttestationChallengeFor), false when it
	// has none. AttestationRequest, CSRRequest and
	// SignVIDVerificationRequest sign over it; without it they answer
	// FAILURE and commissioning stops at the attestation step.
	AttestationChallengeFor(sessionID datatype.SessionID) ([]byte, bool)
	// AdoptFabricIndex moves a PASE session onto the fabric an AddNOC on
	// it installed (operational.Manager.AdoptFabricIndex), through the
	// contract.CommissioningSession the dispatcher hands a command of
	// OperationalCredentials on endpoint 0.
	AdoptFabricIndex(sessionID datatype.SessionID, fabricIndex datatype.FabricIndex) error
	// Sessions lists the open sessions (operational.Manager.Sessions):
	// how the bridge knows that a PASE session exists, which keeps a new
	// PASE exchange out, and clears the PASE sessions when a commissioning
	// ends — CommissioningComplete, a fail-safe that ends without one, a
	// revoked commissioning window.
	Sessions() []operational.SessionInfo
}

// operational.Manager is the module's [SessionRegistry], with every
// optional capability the bridge asks a registry for.
var _ interface {
	SessionRegistry
	PeerSessionLister
	NewestPeerSessionFinder
	PeerActivityReader
	PeerLossOrder
	SessionCounter
	GracefulCloseNotifierSetter
	ReannounceTriggerSetter
	PASECloseNotifierSetter
	ReapExemptionSetter
} = (*operational.Manager)(nil)

// SessionCloseObservable is the session registry's close observation
// (operational.Manager.OnSessionClose): fn runs once per closed session,
// whatever closed it, with every observer in the order it was registered,
// outside the registry's locks; stop removes fn. [Bridge.AttachSessionRegistry]
// registers [Bridge.SessionClosed] through it, so every close path ends
// the session's state in the bridge and closes a TCP connection whose
// last session it was.
type SessionCloseObservable interface {
	OnSessionClose(fn func(sessionID datatype.SessionID)) (stop func())
}

// GracefulCloseNotifierSetter is the optional capability a
// [SessionRegistry] implements to receive the bridge's outbound
// CloseSession sender. The operational manager fires it once per
// session before zeroising the keys on graceful teardown — mirrors
// matter.js ExchangeManager.ts:767 (at effbe2151) observing
// session.gracefulClose and shipping the report via #sendCloseSession.
type GracefulCloseNotifierSetter interface {
	SetGracefulCloseNotifier(fn func(sessionID datatype.SessionID, sess *channel.Session))
}

// ReannounceTriggerSetter is the optional capability a
// [SessionRegistry] implements to receive the bridge's mDNS
// broadcast-resume trigger, fired with the fabric index after a reap /
// eviction leaves a (fabric, peer) pair with zero live sessions
// (matter.js packages/protocol/src/protocol/DeviceAdvertiser.ts:131-150
// at effbe2151).
type ReannounceTriggerSetter interface {
	SetReannounceTrigger(fn func(fabricIndex datatype.FabricIndex))
}

// registryObserver is an observer on an attached registry. stop removes it, nil
// when none is registered; gen counts the attaches, so an attach that lost a race
// to a later one removes its own observer instead of storing it.
type registryObserver struct {
	stop func()
	gen  uint64
}

// AttachSessionRegistry wires the operational session manager into the
// bridge's Secure-Channel path, a port [Bridge.Start] requires
// ([ErrSessionRegistryMissing]). Beyond storing the registry for the
// inbound-CloseSession and shutdown paths, it registers
// [Bridge.SessionClosed] as an observer of every session close
// ([SessionCloseObservable]) and self-wires the reverse hooks when the
// registry supports them: the graceful-close notifier (outbound
// CloseSession StatusReport before key zeroise) and the mDNS reannounce
// trigger, the PASE close hook and the idle reaper's exemption for a
// session that carries a live subscription. Before Start nil detaches it,
// and a detach or a replacing attach removes the bridge's close observer
// from the registry it was registered with; [Bridge.Stop] does too. From
// Start on the registry is fixed: the call returns [ErrRequiredPortFixed]
// and changes nothing.
//
// The close observer runs in the registry's registration order: an
// observer the host registers before this call runs before the bridge's,
// one registered after it runs after it. The node facade registers the
// subscription manager's CloseSession first and its own session events
// last, so a session's subscriptions end before the bridge drops its
// route, and the host hears of the close after both.
func (b *Bridge) AttachSessionRegistry(reg SessionRegistry) error {
	b.mu.Lock()
	if b.requiredPortFixedLocked() {
		b.mu.Unlock()
		return ErrRequiredPortFixed
	}
	if isNilPort(reg) {
		reg = nil
	}
	prevStop := b.registryClose.stop
	b.registryClose.stop = nil
	b.registryClose.gen++
	gen := b.registryClose.gen
	b.sessionRegistry = reg
	b.mu.Unlock()
	if prevStop != nil {
		prevStop()
	}
	if c, ok := reg.(SessionCounter); ok {
		b.obs.sessionCount.Store(&sessionCounterRef{c: c})
	} else {
		b.obs.sessionCount.Store(nil)
	}
	if reg == nil {
		return nil
	}
	stop := reg.OnSessionClose(b.SessionClosed)
	b.mu.Lock()
	current := b.registryClose.gen == gen
	if current {
		b.registryClose.stop = stop
	}
	b.mu.Unlock()
	if !current {
		// A later attach (or a detach) replaced reg while it was being
		// wired; the observer goes with it.
		stop()
	}
	if setter, ok := reg.(GracefulCloseNotifierSetter); ok {
		setter.SetGracefulCloseNotifier(b.sendCloseSessionReport)
	}
	if setter, ok := reg.(ReannounceTriggerSetter); ok {
		setter.SetReannounceTrigger(b.triggerSessionReannounce)
	}
	if setter, ok := reg.(PASECloseNotifierSetter); ok {
		setter.SetOnPaseSessionClose(b.triggerCommissioningReannounce)
	}
	b.wireReapExemption(reg)
	return nil
}

// releaseRegistryCloseObserver removes the bridge's [Bridge.SessionClosed]
// observer from the attached registry; the registry itself stays attached.
// [Bridge.Stop] calls it once the sessions are torn down.
func (b *Bridge) releaseRegistryCloseObserver() {
	b.mu.Lock()
	stop := b.registryClose.stop
	b.registryClose.stop = nil
	b.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// PASECloseNotifierSetter is the optional capability of a
// [SessionRegistry] to report a closed PASE session (secure/operational
// Manager.SetOnPaseSessionClose). [Bridge.AttachSessionRegistry] sets it
// to the commissioning re-advertisement; a registry without it leaves the
// commissionable record as it was when a PASE session closes.
type PASECloseNotifierSetter interface {
	SetOnPaseSessionClose(fn func(sessionID datatype.SessionID))
}

// abortPaseOnStatusReport ends the PASE handshake in progress when the
// commissioner answers it with a failure StatusReport — chip's initiator
// does so when Pake2's key confirmation fails, which is how a wrong
// passcode surfaces. matter.js PaseServer.onNewExchange sees the report as
// a ChannelStatusResponseError: it cancels the pairing without answering
// and frees the server for the next attempt, and since the pairing failed
// before its session was established it emits pairingFailed, which the
// window counts as a failed commissioning attempt
// (packages/protocol/src/session/pase/PaseServer.ts:102-108, :118-120;
// packages/protocol/src/protocol/DeviceCommissioner.ts:251 at effbe2151).
// Without it the handshake kept the single-active-PASE slot until
// pasePairingTimeout, every retry in that minute was dropped as busy, and
// the twenty wrong-passcode attempts of TC-CADMIN-1.9 timed out instead
// of failing. Returns whether the report belonged to the PASE handshake.
func (b *Bridge) abortPaseOnStatusReport(src peerRoute, requestHdr *message.Header, proto message.ProtocolHeader, payload []byte) bool {
	if requestHdr.SessionID != 0 {
		return false
	}
	r, ok := mrp.DecodeStatusReport(payload)
	if !ok || r.General == mrp.GeneralStatusSuccess {
		return false
	}
	key := handshakeKeyOf(requestHdr, proto.ExchangeID)
	span, ours := b.sc.releasePase(key)
	if !ours {
		return false
	}
	span.end(errPASEEnded)
	b.pairSignal(pairsignal.Event{Kind: pairsignal.PASEPeerStatus, General: uint16(r.General), Code: r.Protocol, Peer: srcString(src), Transport: transportOf(src)})
	b.logger.Info("matter.rx.sc.pase_aborted_by_peer",
		slog.String("src", srcString(src)),
		slog.Int("exchange_id", int(proto.ExchangeID)),
		slog.Int("general_code", int(r.General)),
		slog.Int("protocol_code", int(r.Protocol)))
	b.recordFailedAttempt(b.runValues(), attemptPASEPairing)
	b.abandonHandshakeReplies(key)
	// The report itself is acked by the pump, like any reliable message
	// that elicits no reply ([Bridge.AttachAckTracker]).
	return true
}

// secureChannelReport is the body of a Secure Channel StatusReport with
// the general code general and the protocol code code, without protocol
// data — matter.js's SecureChannelStatusMessageSchema, an instance of the
// one ProtocolStatusMessage schema
// (packages/protocol/src/securechannel/SecureChannelStatusMessageSchema.ts:10-14),
// encoded by [mrp.StatusReport.Encode].
func secureChannelReport(general mrp.GeneralStatusCode, code mrp.SecureChannelStatusCode) []byte {
	return mrp.StatusReport{General: general, ProtocolID: mrp.SecureChannelProtocolID, Protocol: uint16(code)}.Encode()
}

// onSecureChannel reports whether r is a Secure Channel report of the
// standard vendor: protocol id 0 with vendor id 0, the whole 32-bit
// vendor-qualified protocol id. Only the initiator's handshake report
// compares it, as connectedhomeip does for a handshake's report
// (src/protocols/secure_channel/PairingSession.h:196 at 043d5633); an
// initial CloseSession does not ([Bridge.handleSecureChannelStatusReport]).
func onSecureChannel(r mrp.StatusReport) bool {
	return r.ProtocolID == mrp.SecureChannelProtocolID && r.VendorID == 0
}

// handleSecureChannelStatusReport services an inbound Secure-Channel
// StatusReport. The only initial StatusReport a peer legitimately
// opens an exchange with is CloseSession — the session it rides on is
// closed immediately (subscription cleanup cascades through the
// registry's close hooks); every other combination is a stray peer
// retransmit and is ignored with a debug log. Mirrors matter.js
// SecureChannelProtocol.ts:54-82 handleInitialStatusReport: non-close
// reports log + close the exchange, CloseSession resolves the session
// and calls session.handlePeerClose (SecureChannelProtocol.ts:81-82
// "Closed by peer"). The report is a CloseSession by its general code
// Success and its protocol code alone, whatever its vendor and protocol
// id: matter.js reads only those two (SecureChannelProtocol.ts:67-70 at
// effbe2151; its decoder returns both ids unchecked,
// packages/protocol/src/protocol/ProtocolStatusMessage.ts:50-66), and so
// does connectedhomeip (src/protocols/secure_channel/
// UnsolicitedStatusHandler.cpp:52 at 043d5633).
func (b *Bridge) handleSecureChannelStatusReport(src peerRoute, requestHdr *message.Header, payload []byte) error {
	r, ok := mrp.DecodeStatusReport(payload)
	isClose := ok &&
		r.General == mrp.GeneralStatusSuccess &&
		r.Protocol == uint16(mrp.SecureChannelStatusCloseSession)
	if !isClose || requestHdr.SessionID == 0 {
		// matter.js ignores unexpected initial StatusReports with a
		// debug log (SecureChannelProtocol.ts:71-77); an unsecured
		// CloseSession is meaningless (session 0 has no keys to drop).
		b.logger.Debug("matter.rx.sc.status_report",
			slog.String("src", srcString(src)),
			slog.Int("session_id", int(requestHdr.SessionID)),
			slog.Int("payload_bytes", len(payload)))
		return nil
	}
	// Deferred: the route goes after the session, and with the session's
	// last route a TCP connection — matter.js closes the channel from
	// #deleteSession, after the session left the table
	// (ExchangeManager.ts:770-788 at effbe2151).
	defer b.unbindSessionRoute(requestHdr.SessionID)
	// Every exchange the session carried dies with it, so any timed
	// deadline it registered can never be consumed. [Bridge.SessionClosed]
	// drops them again when the host's close hook reaches it; this call is
	// the only drop for a host that does not wire that hook, so it stays
	// (review II, N-sess-2).
	b.routing.dropSessionTimedDeadlines(requestHdr.SessionID)
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	if reg == nil {
		b.logger.Debug("matter.rx.sc.close_session.no_registry",
			slog.Int("session_id", int(requestHdr.SessionID)))
		return nil
	}
	pase := b.sessionIsPASE(requestHdr.SessionID)
	b.pairSignal(pairsignal.Event{Kind: pairsignal.PeerClosedSession, PASE: pase, SessionID: uint16(requestHdr.SessionID), Peer: srcString(src), Transport: transportOf(src)})
	// The fabric is read before the close takes the session away.
	detail := b.sessionEventDetail(requestHdr.SessionID, map[string]string{
		diagevent.DetailPeer:      srcString(src),
		diagevent.DetailSessionID: strconv.Itoa(int(requestHdr.SessionID)),
	})
	if pase {
		// Before the session goes, as matter.js emits closedByPeer — and
		// awaits the fail-safe's end — before the session's loss
		// (packages/protocol/src/session/NodeSession.ts:406-409 at
		// effbe2151): the rollback has run by the time the PASE session is
		// gone, so a commissioner's next PBKDFParamRequest, which waits for
		// that, meets no rollback still in flight.
		b.expireFailSafeOnPASEClosed()
	}
	if err := reg.Close(requestHdr.SessionID); err != nil && !pase {
		// Already gone — racing a local reap / fabric teardown. A PASE
		// session the fail-safe's rollback above closed is the peer's
		// close all the same, and is reported below.
		b.logger.Debug("matter.rx.sc.close_session.miss",
			slog.Int("session_id", int(requestHdr.SessionID)),
			slog.Any("err", err))
		return nil
	}
	b.logger.Info("matter.rx.sc.close_session",
		slog.String("src", srcString(src)),
		slog.Int("session_id", int(requestHdr.SessionID)))
	b.diagRing().Record(b.runValues(), diagevent.Event{
		Kind:     diagevent.KindSession,
		Severity: diagevent.SeverityInfo,
		Message:  "A controller closed its secure session with the bridge.",
		Detail:   detail,
	})
	return nil
}

// resolveSessionPeerAddr finds the last-known UDP address for a secure
// session so the graceful CloseSession StatusReport can be routed.
// Resolution order:
//
//  1. the authenticated Secure-Channel receive path's per-session
//     record (StandaloneAcks and other SC datagrams),
//  2. the per-subscription routing targets (a subscribed controller —
//     the common Apple Home case — always has one),
//  3. the owed-ack exchange table (a recent reliable IM request).
//
// Returns nil when the peer address was never observed; the caller
// skips the notification (best-effort, matching the try/catch around
// matter.js ExchangeManager.ts:790-800 #sendCloseSession at effbe2151).
func (b *Bridge) resolveSessionPeerAddr(sessionID datatype.SessionID) peerRoute {
	if addr, ok := b.routes.peerAddr(sessionID); ok && addr != nil {
		return addr
	}
	for t := range b.reports.targets() {
		if t.sessionID == sessionID && t.src != nil {
			return t.src
		}
	}
	for _, t := range onSession(&b.routing.exchangeSrcs, sessionID) {
		if t.src != nil {
			return t.src
		}
	}
	return nil
}

// sendCloseSessionReport ships a Secure-Channel CloseSession
// StatusReport (GeneralCode=SUCCESS, ProtocolCode=CLOSE_SESSION) to
// the session's peer on a fresh bridge-initiated exchange. Wired as
// the operational manager's graceful-close notifier, so it runs while
// the session keys are still live. Strictly best-effort: any failure
// (unknown peer address, encrypt error, socket error) is logged at
// debug and swallowed — matter.js wraps the same send in a
// try/catch-and-warn (ExchangeManager.ts:790-800 #sendCloseSession at
// effbe2151).
//
// Wire shape mirrors matter.js SecureChannelMessenger.ts:199-204 at effbe2151
// (sendCloseSession → #sendStatusReport(Success, CloseSession,
// suppressAck: true)): the report is NOT MRP-tracked, the peer does not
// ack a farewell.
func (b *Bridge) sendCloseSessionReport(sessionID datatype.SessionID, sess *channel.Session) {
	// The session is being torn down whether or not the farewell
	// reaches the peer, so its per-exchange timed deadlines and its
	// learned peer address can never be used again — neither of the
	// early returns below means the session survives. Teardown paths
	// that do not notify the peer fall back to the expiry sweep and to
	// overwrite-on-reuse respectively. As on the inbound CloseSession,
	// this drop stays beside the purge of [Bridge.SessionClosed]: a host
	// that does not wire the registry's close hook to it has no other
	// (review II, N-sess-2).
	b.routing.dropSessionTimedDeadlines(sessionID)
	// Deferred, not dropped here: this farewell still has to be routed
	// on that address, and every exit path must release it.
	// unbindSessionRoute also closes a TCP connection this was the last
	// session of — after the farewell went out on it.
	defer b.unbindSessionRoute(sessionID)
	b.mu.RLock()
	listener := b.listener
	b.mu.RUnlock()
	if sess == nil {
		return
	}
	dst := b.resolveSessionPeerAddr(sessionID)
	if dst != nil && listener == nil && dst.needsListener() {
		return
	}
	if dst == nil {
		b.logger.Debug("matter.tx.sc.close_session.no_peer_addr",
			slog.Int("session_id", int(sessionID)))
		return
	}
	proto := message.ProtocolHeader{
		Initiator:  true,
		Opcode:     uint8(mrp.SCOpcodeStatusReport),
		ExchangeID: b.nextOutboundExchangeID(),
		ProtocolID: mrp.SecureChannelProtocolID,
		NeedsAck:   false,
	}
	body, err := payloadBytes(proto, secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusCloseSession))
	if err != nil {
		b.logger.Debug("matter.tx.sc.close_session.encode",
			slog.Int("session_id", int(sessionID)),
			slog.Any("err", err))
		return
	}
	// Stamp the peer's view of the SessionID so their inbound table
	// resolves the session — see [Bridge.sendReply] for the rationale.
	hdr := message.Header{SessionID: sess.PeerSessionID()}
	if hdr.SessionID == 0 {
		hdr.SessionID = sessionID
	}
	// Deliberately NOT [Bridge.encryptSecureOutbound]: the farewell seals
	// for a session that is being torn down — its manager entry is already
	// gone, and refreshing activity on a dying session would be
	// meaningless at best.
	enc, err := sess.Encrypt(&hdr, body)
	if err != nil {
		b.logger.Debug("matter.tx.sc.close_session.encrypt",
			slog.Int("session_id", int(sessionID)),
			slog.Any("err", err))
		return
	}
	datagram, err := packetBytes(hdr, enc)
	if err != nil {
		b.logger.Debug("matter.tx.sc.close_session.encode",
			slog.Int("session_id", int(sessionID)),
			slog.Any("err", err))
		return
	}
	if err := b.sendRouted(listener, dst, sessionID, datagram); err != nil {
		b.logger.Debug("matter.tx.sc.close_session.send",
			slog.Int("session_id", int(sessionID)),
			slog.Any("err", err))
		return
	}
	b.logger.Debug("matter.tx.sc.close_session",
		slog.String("peer", srcString(dst)),
		slog.Int("session_id", int(sessionID)))
}

// closeSecureSessionsForShutdown drains every operational session with
// a best-effort CloseSession StatusReport per peer, bounded by
// [stopSessionCloseBudget]. Called by [Bridge.Stop] BEFORE the UDP
// listener is torn down — without the farewell, controllers keep their
// CASE sessions alive and show the bridge unresponsive for minutes
// after a restart while their retransmits time out. The overall select
// cap guarantees Stop never blocks on the teardown even if the
// registry wedges; the registry additionally enforces the same
// deadline per notification.
func (b *Bridge) closeSecureSessionsForShutdown() {
	b.mu.RLock()
	started := b.started
	reg := b.sessionRegistry
	b.mu.RUnlock()
	if !started || reg == nil {
		return
	}
	deadline := b.clk().Now().Add(stopSessionCloseBudget)
	done := make(chan int, 1)
	go func() { done <- reg.CloseAllGraceful(deadline) }()
	// The budget's timer is stopped on either branch, so none stays armed
	// on the bridge's clock after Stop.
	budget := b.clk().NewTimer(stopSessionCloseBudget)
	defer budget.Stop()
	select {
	case n := <-done:
		if n > 0 {
			b.logger.Info("matter.bridge.stop.sessions_closed", slog.Int("count", n))
		}
	case <-budget.C():
		b.logger.Warn("matter.bridge.stop.session_close_timeout",
			slog.Duration("budget", stopSessionCloseBudget))
	}
}

// expireFailSafeOnPASEClosed ends the fail-safe armed over the PASE session
// the peer just closed with CloseSession: matter.js ends the fail-safe
// context when the session it was armed over is closed by the peer
// (packages/protocol/src/common/FailsafeContext.ts:77-86 at effbe2151),
// an administrator's CASE session included; connectedhomeip when the PASE
// session is released (src/app/server/CommissioningWindowManager.cpp:676-690
// at 043d5633). Only a PASE session's close reaches the expirer, as in
// connectedhomeip (notes/parity/by_design.md BD-chip-FailSafeEndsOnPASECloseOnly).
func (b *Bridge) expireFailSafeOnPASEClosed() {
	w := b.CommissioningWindow()
	if w == nil || w.failSafeExpirer == nil {
		return
	}
	// The rollback runs to its end under the run's values, Stop or not.
	w.failSafeExpirer.ExpireFailSafeOnPASEClosed(b.runValues())
}
