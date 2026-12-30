// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// paseWindowAndSessionGates are the first gates of [Bridge.dispatchPase]. It
// reports whether the request was handled here.
//
// A PBKDFParamRequest is refused while no PASE acceptor is attached. The
// commissioning window attaches and detaches its acceptor as it opens and
// closes, in one step with its state ([CommissioningWindow]); matter.js's PASE
// server is set and removed with the window the same way
// (packages/protocol/src/protocol/DeviceCommissioner.ts:242-249, :327 at
// 2fc8945be).
func (b *Bridge) paseWindowAndSessionGates(rx inbound) (handled bool) {
	if mrp.SCOpcode(rx.proto.Opcode) == mrp.SCOpcodePBKDFParamRequest && b.sc.paseHandlerProvider() == nil {
		// Before the PASE-session gate: the window's timer closes the
		// window without closing a PASE session that is still alive
		// (CommissioningWindow.closeLocked), and with no PASE server set
		// matter.js answers whatever sessions remain
		// (SecureChannelProtocol.ts:122-130 at 2fc8945be).
		b.refusePaseWindowClosed(rx)
		return true
	}
	if b.paseSessionExists() {
		if mrp.SCOpcode(rx.proto.Opcode) == mrp.SCOpcodePBKDFParamRequest {
			b.pairSignal(pairsignal.Event{Kind: pairsignal.PASERefused, Cause: "session-exists", Peer: srcString(rx.src), Transport: transportOf(rx.src)})
		}
		// An established PASE session that is not closing: no new PASE
		// exchange is accepted until it ends. matter.js ignores the
		// exchange (PaseServer.ts:86-88 at 2fc8945be); connectedhomeip
		// unregisters the PBKDFParamRequest handler once the PASE session is
		// established (src/app/server/CommissioningWindowManager.cpp:263,
		// :611-612 at 043d5633). Nothing is resolved or counted; the MRP
		// layer has already acknowledged the datagram.
		b.logPerDatagram(b.handlerContext(), slog.LevelInfo, "matter.rx.sc.pase_session_exists",
			slog.String("src", srcString(rx.src)),
			slog.Int("opcode", int(rx.proto.Opcode)),
			slog.Int("exchange_id", int(rx.proto.ExchangeID)))
		return true
	}
	return false
}

// refusePaseWindowClosed answers a PBKDFParamRequest that meets no PASE
// acceptor with a failure report (GeneralFailure, InvalidParameter); the
// pairing report names it window-closed, which is what leaves a node without
// one. matter.js sends InvalidParam when no PASE server is set
// (SecureChannelProtocol.ts:122-130 at 2fc8945be). It begins no handshake: the
// single-active-PASE claim is not taken and no PASE failure is counted.
func (b *Bridge) refusePaseWindowClosed(rx inbound) {
	b.pairSignal(pairsignal.Event{Kind: pairsignal.PASERefused, Cause: "window-closed", Peer: srcString(rx.src), Transport: transportOf(rx.src)})
	b.logPerDatagram(b.handlerContext(), slog.LevelInfo, "matter.rx.sc.pase_window_closed",
		slog.String("src", srcString(rx.src)),
		slog.Int("exchange_id", int(rx.proto.ExchangeID)))
	body := secureChannelReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam)
	if err := b.sendHandshakeFailureReport(rx, body, handshakePeerTimingOf(nil, b.clk().Now())); err != nil {
		b.logger.Debug("matter.rx.sc.pase_window_closed.status_report_send_failed", slog.Any("err", err))
	}
}

// paseMaxErrors is the number of failed commissioning attempts within a
// commissioning window that closes the window ([Bridge.recordFailedAttempt]).
// Mirrors matter.js packages/protocol/src/protocol/DeviceCommissioner.ts:44
// at 2fc8945be (MAX_FAILED_COMMISSIONING_ATTEMPTS = 20). Without this cap an
// attacker on the LAN could hammer passcode guesses for the whole window
// — up to 900 s commissioned, or 48 h for an uncommissioned bridge.
const paseMaxErrors = 20

// failedAttempt is what made a commissioning attempt fail.
type failedAttempt uint8

const (
	// attemptPASEPairing: a PASE pairing failed before its session was
	// established.
	attemptPASEPairing failedAttempt = iota
	// attemptFailSafeEnded: a fail-safe armed in the open window ended
	// without commissioning.
	attemptFailSafeEnded
)

// String is the reason matter.js logs for the attempt
// (DeviceCommissioner.ts:171, :251 at 2fc8945be).
func (a failedAttempt) String() string {
	if a == attemptFailSafeEnded {
		return "fail-safe ended without commissioning"
	}
	return "PASE pairing failed"
}

// paseLockoutCooldown is how long PASE stays refused after the first time
// [paseMaxErrors] is reached, and [paseLockoutMaxCooldown] is the ceiling
// the doubling backoff runs into.
//
// matter.js and chip both end the refusal with the commissioning window:
// matter.js counts failed attempts per window and, at
// MAX_FAILED_COMMISSIONING_ATTEMPTS = 20, closes the window
// (DeviceCommissioner.ts:44, :181-198), with no timer keeping PASE refused
// afterwards; chip calls
// CommissioningWindowManager::Cleanup once mFailedCommissioningAttempts
// reaches kMaxFailedCommissioningAttempts
// (src/app/server/CommissioningWindowManager.cpp:171-207 at 043d5633). Neither can lock pairing out
// beyond the window, because neither keeps a passcode acceptor armed once
// the window closes. This module can: the node facade opens its own window
// again by itself when the lockout ends (node, reopenAfterLockout), and a host
// may keep a standing acceptor with no window open. Either way the passcode is
// answered again, so the refusal needs a time of its own that grows; without
// the expiry 20 malformed Pake1s from any LAN host would disable pairing until
// the operator opens a window or restarts the daemon.
//
// 20 guesses per 15 min (80/h) leaves the ~10^8 valid-passcode space out
// of reach while keeping an operator who mistyped the code waiting
// minutes, not hours — and opening a pairing window clears the lockout
// immediately.
const (
	paseLockoutCooldown    = 15 * time.Minute
	paseLockoutMaxCooldown = 4 * time.Hour
)

// paseSessionExists reports whether the attached session registry holds an
// established PASE session that is not closing. A session whose close the
// bridge has scheduled ([Bridge.paseSessionsCloser]) is closing from that
// moment, as a matter.js session is from initiateClose on
// (packages/protocol/src/session/Session.ts:190-192 `isClosing`, :304-311
// at 2fc8945be), though it stays in the table until the response its close
// follows is out.
func (b *Bridge) paseSessionExists() bool {
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	if reg == nil {
		return false
	}
	return b.gate.closing().anyOpen(paseSessionsOf(reg))
}

// recordFailedAttempt counts one failed commissioning attempt and, when the
// count reaches [paseMaxErrors], closes the open commissioning window and
// engages a timed PASE lockout. Mirrors matter.js
// packages/protocol/src/protocol/DeviceCommissioner.ts:181-199 at 2fc8945be
// (#countFailedAttempt): a window counts a PASE pairing that failed before
// its session was established (pairingFailed, wired at :251) and a fail-safe
// that ends without commissioning (:160-174, here
// [Bridge.failSafeSessionsClosed]), from 0 at each open (:289-299; here the
// first attempt after a window opened starts the count again), and closes
// the window at MAX_FAILED_COMMISSIONING_ATTEMPTS (:44, :191-198). The
// window closes as the end of commissioning closes it
// ([CommissioningWindow.EndCommissioning]), not as RevokeCommissioning does:
// matter.js's #closeWindow (:318-334) stops the timer, removes the PASE
// commissioner and leaves commissioning mode, and touches neither the
// fail-safe nor a PASE session — a commissioning already past PASE keeps
// its fail-safe and its pending fabric.
//
// Ahead of matter.js (BD-Matter-PASE-TimedLockout): the cap engages a timed
// PASE lockout as well, whichever kind of attempt reached it, and PASE
// failures on a standing acceptor with no window open are counted too —
// matter.js has no PASE server then. The PASE half is counted for every
// message that ended a pairing by its refusal — not for one no handler was
// there to take ([ErrPaseHandlerMissing]) — an expired pairing claim, a
// repeated PBKDFParamRequest and the peer's failure StatusReport; only it
// moves [contract.MetricPASEFailures].
func (b *Bridge) recordFailedAttempt(ctx context.Context, reason failedAttempt) {
	if reason == attemptPASEPairing {
		b.count(ctx, contract.MetricPASEFailures)
	}
	counted := b.gate.countAttempt(b.clk().Now())
	if b.logger != nil {
		b.logger.Info("matter.commissioning.attempt_failed",
			slog.Int("attempt", counted.n),
			slog.Int("max", paseMaxErrors),
			slog.String("reason", reason.String()))
	}
	cooldown := counted.cooldown
	if cooldown == 0 {
		return
	}
	b.count(ctx, contract.MetricPASELockouts)
	win := b.CommissioningWindow()
	b.logger.Warn("matter.rx.sc.pase_bruteforce",
		slog.Int("max_errors", paseMaxErrors),
		slog.Duration("lockout", cooldown),
		slog.String("reason", reason.String()),
		slog.String("hint", "too many failed commissioning attempts; closing the commissioning window and refusing PASE for the lockout period"))
	b.diagRing().Record(ctx, diagevent.Event{
		Kind:     diagevent.KindPairing,
		Severity: diagevent.SeverityError,
		Message: "Pairing was locked after too many failed attempts. A device " +
			"that is not paired yet can be paired again after the lockout " +
			"period, when its own pairing window opens again; opening a new " +
			"pairing window unlocks it immediately.",
		Detail: map[string]string{
			"max_errors":       strconv.Itoa(paseMaxErrors),
			"lockout_duration": cooldown.String(),
		},
	})
	if win != nil {
		// The window the attempts were counted for, not one opened since
		// (DeviceCommissioner.ts:198 at 2fc8945be). A host's
		// callback of the close may attach a standing acceptor or bring the
		// node's own window back: the lockout stays through both
		// ([attemptCounter.reset]).
		win.closeOnly(WindowClosedFailedAttempts, counted.window)
	}
}

// paseLockedOut reports whether PASE is currently refused because the
// brute-force cap fired. Closing the commissioning window is not enough on its
// own: a host's standing acceptor answers the configured passcode with no
// window open, and the node brings its own window back after a basic one, so
// without this refusal the guessing continues after the cap.
//
// The refusal expires by itself after the cooldown
// ([attemptCounter.fail]) — a permanent latch would hand any LAN
// host a pairing kill switch for the daemon's lifetime. Opening a pairing
// window clears it immediately, which is the operator-visible way back.
func (b *Bridge) paseLockedOut() bool {
	until := b.gate.lockoutUntil()
	return !until.IsZero() && b.clk().Now().Before(until)
}

// resetPaseFailures gives a fresh PASE acceptor
// ([Bridge.AttachPaseHandlerProvider]) its own [paseMaxErrors] budget and an
// unlocked PASE path, but for one attached because the lockout closed the
// window ([attemptCounter.reset]).
func (b *Bridge) resetPaseFailures() {
	b.gate.resetAttempts()
}
