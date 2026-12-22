// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"log/slog"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// sigma3EstablisherOf returns the adapter whose Sigma3 established a session
// in this step and that session's id as the step set it; nil when the step
// established nothing or its handler is not a [CaseAdapter]. The id is the
// step's, never read back from the adapter: another peer's resume on a
// handler the provider shares between keys may have replaced the adapter's
// established session by then, and the Success's send would complete or close
// that one (R4-sec-4402).
func sigma3EstablisherOf(handler any) (a *CaseAdapter, sessionID datatype.SessionID) {
	step, ok := handler.(*sigma3Step)
	if !ok {
		return nil, 0
	}
	sessionID, ok = step.establishedSession()
	if !ok {
		return nil, 0
	}
	a, ok = step.handler.(*CaseAdapter)
	if !ok {
		return nil, 0
	}
	return a, sessionID
}

// caseAdapterOf returns the [CaseAdapter] a CASE step ran on — the handler
// itself or the handler of a [sigma1Step] / [sigma3Step] — or nil.
func caseAdapterOf(handler any) *CaseAdapter {
	switch h := handler.(type) {
	case *CaseAdapter:
		return h
	case *sigma1Step:
		a, _ := h.handler.(*CaseAdapter)
		return a
	case *sigma3Step:
		a, _ := h.handler.(*CaseAdapter)
		return a
	}
	return nil
}

// settleAwaitedResume ends the wait of a resumed session for the
// initiator's StatusReport on the exchange key names: a Success
// (general and protocol code Success) establishes it, any other report
// fails its handshake and closes it. A report on an exchange no resumed
// session waits on changes nothing. The handler is resolved without
// building one: a provider is asked only for a key whose Sigma1 record it
// still holds. Mirrors matter.js
// packages/protocol/src/session/case/CaseServer.ts:213-219 at effbe2151
// (waitForSuccess, then completeEstablishmentOf; a failure force-closes the
// session) and SecureChannelMessenger.ts:251-276 (what counts as Success).
func (b *Bridge) settleAwaitedResume(key HandshakeKey, payload []byte) {
	a := b.awaitingResumeAdapter(key)
	if a == nil {
		return
	}
	id, ok := a.takeAwaitedResume(key)
	if !ok {
		return
	}
	r, decoded := mrp.DecodeStatusReport(payload)
	success := decoded && r.General == mrp.GeneralStatusSuccess && r.Protocol == uint16(mrp.SecureChannelStatusSuccess)
	if !a.completeEstablishment(id, success) {
		b.logger.Debug("matter.rx.sc.resume_not_established",
			slog.Int("session_id", int(id)),
			slog.Int("general_code", int(r.General)))
	}
	// The wait was what held the resumption's record.
	b.endSigma1RecordIfOver(key)
}

// endsAwaitedResume reports whether a message of opcode on the unsecured
// session ends the wait of a resumed session on its exchange
// ([Bridge.endAwaitedResume]) here, before the opcode is routed: every
// opcode but the StatusReport that answers it, an acknowledgement, and a
// Sigma1, which its own case judges — a copy of the Sigma1 that began the
// resumption (same bytes, [Bridge.markSigma1Replied]) leaves the wait, as
// matter.js never reads a duplicate (ExchangeManager.ts:353-359,
// MessageExchange.ts:514-524 at db91886c), and any other Sigma1 ends it.
func endsAwaitedResume(opcode mrp.SCOpcode) bool {
	switch opcode {
	case mrp.SCOpcodeStatusReport, mrp.StandaloneAckOpcode, mrp.SCOpcodeSigma1:
		return false
	default:
		return true
	}
}

// awaitingResumeAdapter is the CASE adapter that may hold a resumed
// session waiting on the exchange key names, resolved without building
// one: the provider is asked only for a key whose Sigma1 record the router
// still holds; nil without a provider, without that record, or when the
// provider's handler is not a [CaseAdapter].
func (b *Bridge) awaitingResumeAdapter(key HandshakeKey) *CaseAdapter {
	held := b.sc.sigma1Held(key)
	b.mu.RLock()
	provider := b.caseProvider
	b.mu.RUnlock()
	if provider == nil || !held {
		return nil
	}
	a, _ := provider.Resolve(key).(*CaseAdapter)
	return a
}

// armResumeDeadline (re)starts the deadline of a's wait for the initiator's
// Success on the exchange key names. matter.js reads that Success with the
// exchange's response timeout, which starts once its Sigma2_Resume's send
// returned — acknowledged over MRP, written over a connection — and on its
// expiry force-closes the session
// (packages/protocol/src/session/case/CaseServer.ts:213-219,
// MessageExchange.ts:894-917 at effbe2151), the timeout the responder's
// wait for Sigma3 has too ([Bridge.caseSigma3Wait]). Over a connection
// (overConn) it runs from the send. Over UDP it runs from the
// acknowledgement ([Bridge.unsecuredReplyAcknowledged]); armed at the send
// (atSend) it first covers the reply's whole time on the unsecured session
// ([unsecuredEntryLifetime]) as well, so a Sigma2_Resume whose entry lost
// its place in the retransmit table still ends the wait. Only a session a
// host installed establishing waits ([CaseAdapter.completesEstablishment]):
// one installed established has nothing to wait for.
func (b *Bridge) armResumeDeadline(a *CaseAdapter, key HandshakeKey, overConn, atSend bool) {
	if !a.completesEstablishment() {
		return
	}
	d := b.caseSigma3Wait(overConn)
	if atSend && !overConn {
		d += unsecuredEntryLifetime
	}
	a.armAwaitedResume(key, b.clk(), d, !atSend, func(id datatype.SessionID) {
		b.logger.Info("matter.rx.sc.resume_success_timeout",
			slog.Int("session_id", int(id)))
		b.failResume(a, id)
		b.endSigma1RecordIfOver(key)
	})
}

// endAwaitedResume ends the wait of a resumed session on the exchange key
// names without its Success: the handshake failed, and a session a host
// installed establishing is closed ([Bridge.failResume]). Nothing waits on
// key: nothing happens. It returns the session it ended and whether that
// was closed (by entry); one installed established is left to the callers
// that close by id, as before.
func (b *Bridge) endAwaitedResume(key HandshakeKey) (sessionID datatype.SessionID, byEntry bool) {
	a := b.awaitingResumeAdapter(key)
	if a == nil {
		return 0, false
	}
	id, ok := a.takeAwaitedResume(key)
	if !ok {
		return 0, false
	}
	byEntry = b.failResume(a, id)
	// The wait was what held the resumption's record.
	b.endSigma1RecordIfOver(key)
	return id, byEntry
}

// failResume closes the resumed session id, a's, whose handshake failed
// before it was established: through a's host hook, which closes the
// installed session itself and not whatever holds its id by then (decision
// 159) — a force close, no CloseSession (matter.js CaseServer.ts:216-219 at
// effbe2151); for a host without the hook nothing here: it installed the
// session established, and the callers close it by id where they did
// before ([Bridge.closeUnacknowledgedResume]). It
// reports whether the session was closed by entry.
func (b *Bridge) failResume(a *CaseAdapter, id datatype.SessionID) bool {
	if !a.completesEstablishment() {
		return false
	}
	a.completeEstablishment(id, false)
	return true
}

// closeUnacknowledgedResume closes the secure session a resumption installed
// whose Sigma2_Resume the initiator did not acknowledge: its
// retransmissions were spent, its time on the unsecured session ran out
// ([tickOutboundReliable]), it could not be sent ([Bridge.handleCase]) or
// its handshake was ended ([Bridge.abandonHandshakeReplies]). That is
// matter.js's outcome: its send returns only once the message is
// acknowledged (packages/protocol/src/protocol/MessageExchange.ts:844-852
// at effbe2151), and a send that fails — its acknowledgement missing
// included — force-closes the session, which was registered before the
// send and is not yet established
// (packages/protocol/src/session/case/CaseServer.ts:186-199, :206-219 at
// effbe2151). A session a host installed establishing was closed by entry
// by entry, where the handshake key is known ([Bridge.endAwaitedResume]),
// and never reaches here: its retransmit entry names no session
// ([Bridge.handleCase], F-b25ed960-38). The controller's CASE
// responder closes such a session too (client/handshake). It is a liveness
// rule, not a defence: an acknowledgement authenticates nothing. An entry
// that lost its place in the retransmit table to a newer one
// ([unsecuredEntryLimit]) closes nothing — its datagram went out, and the
// peer's acknowledgement may still come; the session is left to the idle
// reaper. Review II, R2-P6-sec-3320.
func (b *Bridge) closeUnacknowledgedResume(sessionID datatype.SessionID) {
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	b.logger.Info("matter.rx.sc.resume_unacknowledged",
		slog.Int("session_id", int(sessionID)))
	if reg == nil {
		return
	}
	if err := reg.Close(sessionID); err != nil {
		b.logger.Debug("matter.rx.sc.resume_unacknowledged.miss",
			slog.Int("session_id", int(sessionID)),
			slog.Any("err", err))
	}
}
