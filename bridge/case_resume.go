// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// settleAwaitedResume ends the wait of a resumed session for the
// initiator's StatusReport on the exchange key names: a Success
// (general and protocol code Success) establishes it, any other report
// fails its handshake and closes it. A report on an exchange no resumed
// session waits on, or whose record is gone, changes nothing. Mirrors matter.js
// packages/protocol/src/session/case/CaseServer.ts:213-219 at effbe2151
// (waitForSuccess, then completeEstablishmentOf; a failure force-closes the
// session) and SecureChannelMessenger.ts:251-276 (what counts as Success).
func (b *Bridge) settleAwaitedResume(key HandshakeKey, payload []byte) {
	w := b.sc.takeResume(key)
	if w == nil {
		return
	}
	r, decoded := mrp.DecodeStatusReport(payload)
	success := decoded && r.General == mrp.GeneralStatusSuccess && r.Protocol == uint16(mrp.SecureChannelStatusSuccess)
	if !w.adapter.completeEstablishment(w.session, success) {
		b.logger.Debug("matter.rx.sc.resume_not_established",
			slog.Int("session_id", int(w.session)),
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
// MessageExchange.ts:514-524 at effbe2151), and any other Sigma1 ends it.
func endsAwaitedResume(opcode mrp.SCOpcode) bool {
	switch opcode {
	case mrp.SCOpcodeStatusReport, mrp.StandaloneAckOpcode, mrp.SCOpcodeSigma1:
		return false
	default:
		return true
	}
}

// awaitResume starts the wait of the session a's resume installed for the
// initiator's Success, before the Sigma2_Resume goes out: a Success that
// overtakes the send's return finds it. A wait it replaces, which the Sigma1's
// dispatch did not end, fails: no session is left waiting without its deadline.
//
// matter.js reads that Success with the
// exchange's response timeout, which starts once its Sigma2_Resume's send
// returned — acknowledged over MRP, written over a connection — and on its
// expiry force-closes the session
// (packages/protocol/src/session/case/CaseServer.ts:213-219,
// MessageExchange.ts:894-917 at effbe2151), the timeout the responder's
// wait for Sigma3 has too ([Bridge.caseSigma3Wait]). Over a connection
// (overConn) it runs from the send. Over UDP it runs from the
// acknowledgement ([Bridge.resumeAcknowledged]); from the send
// it first covers the reply's whole time on the unsecured session
// ([unsecuredEntryLifetime]) as well, so a Sigma2_Resume whose entry lost
// its place in the retransmit table still ends the wait.
func (b *Bridge) awaitResume(key HandshakeKey, a *CaseAdapter, session datatype.SessionID, overConn bool) *resumeWait {
	w := &resumeWait{adapter: a, session: session}
	if replaced := b.sc.awaitSuccess(key, w); replaced != nil && replaced.session != session {
		replaced.fail()
	}
	d := b.caseSigma3Wait(overConn)
	if !overConn {
		d += unsecuredEntryLifetime
	}
	b.armResume(key, w, d)
	return w
}

// resumeAcknowledged follows the acknowledgement of a reply of the handshake
// key: the wait for the Success of the resumption it answered runs from now.
func (b *Bridge) resumeAcknowledged(key HandshakeKey) {
	if w := b.sc.resumeAcked(key); w != nil {
		b.armResume(key, w, b.caseSigma3Wait(false))
	}
}

// armResume gives the wait w of key the deadline d. Only a session a
// host installed establishing waits ([CaseAdapter.completesEstablishment]):
// one installed established has nothing to wait for.
func (b *Bridge) armResume(key HandshakeKey, w *resumeWait, d time.Duration) {
	if !w.adapter.completesEstablishment() {
		return
	}
	b.sc.armResume(key, w, b.clk(), d, func() {
		b.logger.Info("matter.rx.sc.resume_success_timeout",
			slog.Int("session_id", int(w.session)))
		w.fail()
		b.endSigma1RecordIfOver(key)
	})
}

// endAwaitedResume ends the wait of a resumed session on the exchange key
// names without its Success: the handshake failed, and a session a host
// installed establishing is closed ([resumeWait.fail]). Nothing waits on
// key: nothing happens. It returns the session it ended and whether that
// was closed (by entry); one installed established is left to the callers
// that close by id, as before.
func (b *Bridge) endAwaitedResume(key HandshakeKey) (sessionID datatype.SessionID, byEntry bool) {
	w := b.sc.takeResume(key)
	if w == nil {
		return 0, false
	}
	byEntry = w.fail()
	// The wait was what held the resumption's record.
	b.endSigma1RecordIfOver(key)
	return w.session, byEntry
}

// fail closes the resumed session, whose handshake failed
// before it was established: through its adapter's host hook, which closes the
// installed session itself and not whatever holds its id by then (decision
// 159) — a force close, no CloseSession (matter.js CaseServer.ts:216-219 at
// effbe2151); for a host without the hook nothing here: it installed the
// session established, and the callers close it by id where they did
// before ([Bridge.closeUnacknowledgedResume]). It
// reports whether the session was closed by entry.
func (w *resumeWait) fail() bool {
	if !w.adapter.completesEstablishment() {
		return false
	}
	w.adapter.completeEstablishment(w.session, false)
	return true
}

// closeUnacknowledgedResume closes the secure session a resumption installed
// whose Sigma2_Resume the initiator did not acknowledge: its
// retransmissions were spent, its time on the unsecured session ran out
// ([tickOutboundReliable]), it could not be sent ([Bridge.answerResume]) or
// its handshake was ended ([Bridge.abandonHandshakeReplies]). That is
// matter.js's outcome: its send returns only once the message is
// acknowledged (packages/protocol/src/protocol/MessageExchange.ts:844-852
// at effbe2151), and a send that fails — its acknowledgement missing
// included — force-closes the session, which was registered before the
// send and is not yet established
// (packages/protocol/src/session/case/CaseServer.ts:186-199, :206-219 at
// effbe2151). A session a host installed establishing was closed by entry,
// where the handshake key is known ([Bridge.endAwaitedResume]),
// and never reaches here: its retransmit entry names no session
// ([Bridge.answerResume], F-b25ed960-38). The controller's CASE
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
