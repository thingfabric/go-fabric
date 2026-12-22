// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"net"
	"strconv"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// paseWindowClosed reports whether a PBKDFParamRequest meets a closed
// commissioning window: a window is attached ([Bridge.AttachCommissioningWindow])
// and closed, and no PASE provider is, as a node detaches its acceptor when
// its window closes. A bridge without a window, or with a provider
// attached, is not in that state: an unattached PASE port stays the
// fail-closed noop, and an attached provider runs the handshake.
func (b *Bridge) paseWindowClosed() bool {
	provider := b.sc.paseHandlerProvider()
	b.mu.RLock()
	win := b.commissioningWindow
	b.mu.RUnlock()
	if provider != nil || win == nil {
		return false
	}
	return !win.isOpen()
}

// paseWindowSettleBound bounds [Bridge.awaitPaseAcceptorOfOpening]: a
// transition hook that does not return — a host observer blocking — delays
// the one waiting PBKDFParamRequest by at most this, well inside the
// commissioner's wait for the PBKDFParamResponse, and it is then judged
// as before. The bound runs on the bridge's clock: on a fake clock nobody
// advances it does not fire, and the wait lasts until the bridge stops
// (its handler context) — one goroutine, as only one waits per
// transition.
const paseWindowSettleBound = 2 * time.Second

// awaitPaseAcceptorOfOpening is the wait for the gap between a window's
// open and the PASE acceptor its transition hook attaches. The window's
// state changes under its lock and its hooks run after it is released
// ([CommissioningWindow.transitionHooks]); the node facade attaches the
// acceptor in its hook. A PBKDFParamRequest in between meets an open
// window and no acceptor, and the fail-closed noop leaves it unanswered.
// matter.js has no such gap: it sets the PASE commissioner and then opens
// the window in one synchronous step
// (packages/protocol/src/protocol/DeviceCommissioner.ts:249-250 at
// db91886c). The node cannot attach first: an acceptor attached to a
// window that then fails to open would run PASE on a closed window
// ([Bridge.paseWindowClosed] defers to an attached acceptor), and an
// attach under the window's lock inverts the facade's lock order.
//
// It waits only in that state — no acceptor attached, the window open, a
// transition of it running — and only one request per transition
// ([CommissioningWindow.claimSettleWait]): a second request of the same
// transition, and every request after one wait of it ran out its bound,
// is judged at once, as before. A flood of PBKDFParamRequests thus holds
// at most one dispatch slot for at most the bound.
//
// It reports whether it waited: the caller then reads the window-closed
// and PASE-session gates again ([Bridge.paseWindowAndSessionGates]).
func (b *Bridge) awaitPaseAcceptorOfOpening() (waited bool) {
	attached := b.sc.paseHandlerProvider() != nil
	b.mu.RLock()
	win := b.commissioningWindow
	b.mu.RUnlock()
	if win == nil || attached || !win.isOpen() || !win.claimSettleWait() {
		return false
	}
	timer := b.clk().NewTimer(paseWindowSettleBound)
	defer timer.Stop()
	if !win.awaitSettled(b.handlerContext().Done(), timer.C()) {
		// One per transition: only one request waits per transition.
		b.logger.Warn("matter.rx.sc.pase_window_unsettled",
			slog.Duration("timeout", paseWindowSettleBound))
	}
	return true
}

// paseWindowAndSessionGates are the first gates of [Bridge.dispatchPase],
// read again after [Bridge.awaitPaseAcceptorOfOpening] waited. It reports
// whether the request was handled here.
func (b *Bridge) paseWindowAndSessionGates(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader) (handled bool) {
	if mrp.SCOpcode(proto.Opcode) == mrp.SCOpcodePBKDFParamRequest && b.paseWindowClosed() {
		// Before the PASE-session gate: the window's timer closes the
		// window without closing a PASE session that is still alive
		// (CommissioningWindow.closeLocked), and with no PASE server set
		// matter.js answers whatever sessions remain
		// (SecureChannelProtocol.ts:122-130 at db91886c).
		b.refusePaseWindowClosed(src, requestHdr, proto)
		return true
	}
	if b.paseSessionExists() {
		if mrp.SCOpcode(proto.Opcode) == mrp.SCOpcodePBKDFParamRequest {
			b.pairSignal(pairsignal.Event{Kind: pairsignal.PASERefused, Cause: "session-exists", Peer: srcString(src), Transport: transportOf(src)})
		}
		// An established PASE session that is not closing: no new PASE
		// exchange is accepted until it ends. matter.js ignores the
		// exchange ("Pairing already in progress (PASE session exists)",
		// PaseServer.ts:84-86 at db91886c); connectedhomeip unregisters the
		// PBKDFParamRequest handler once the PASE session is established
		// (src/app/server/CommissioningWindowManager.cpp:211, :224 and
		// :560-561 at 6170af84). Nothing is resolved or counted; the MRP
		// layer has already acknowledged the datagram.
		b.logger.Info("matter.rx.sc.pase_session_exists",
			slog.String("src", srcString(src)),
			slog.Int("opcode", int(proto.Opcode)),
			slog.Int("exchange_id", int(proto.ExchangeID)))
		return true
	}
	return false
}

// refusePaseWindowClosed answers a PBKDFParamRequest that meets a closed
// commissioning window ([Bridge.paseWindowClosed]) with a failure report
// (GeneralFailure, InvalidParameter). matter.js sends InvalidParam when no
// PASE server is set (SecureChannelProtocol.ts:122-130 at db91886c; review
// II, owner decision 97). It begins no handshake: the single-active-PASE claim
// is not taken and no PASE failure is counted.
func (b *Bridge) refusePaseWindowClosed(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader) {
	b.pairSignal(pairsignal.Event{Kind: pairsignal.PASERefused, Cause: "window-closed", Peer: srcString(src), Transport: transportOf(src)})
	b.logger.Info("matter.rx.sc.pase_window_closed",
		slog.String("src", srcString(src)),
		slog.Int("exchange_id", int(proto.ExchangeID)))
	body := secureChannelReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam)
	if err := b.sendHandshakeFailureReport(src, requestHdr, proto, body, handshakePeerTimingOf(nil, b.clk().Now())); err != nil {
		b.logger.Debug("matter.rx.sc.pase_window_closed.status_report_send_failed", slog.Any("err", err))
	}
}

// paseMaxErrors is the number of failed commissioning attempts within a
// commissioning window that closes the window ([Bridge.recordFailedAttempt]).
// Mirrors matter.js packages/protocol/src/protocol/DeviceCommissioner.ts:44
// at db91886c (MAX_FAILED_COMMISSIONING_ATTEMPTS = 20). Without this cap an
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
// (DeviceCommissioner.ts:171, :251 at db91886c).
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
// (CommissioningWindowManager.cpp:160-192). Neither can lock pairing out
// beyond the window, because neither keeps a passcode acceptor armed once
// the window closes. This bridge does: an uncommissioned daemon answers
// PASE from its configured passcode with no window open, so the refusal
// needs its own expiry or 20 malformed Pake1s from any LAN host would
// disable pairing until the operator restarts the daemon.
//
// 20 guesses per 15 min (80/h) leaves the ~10^8 valid-passcode space out
// of reach while keeping an operator who mistyped the code waiting
// minutes, not hours — and opening a pairing window clears the lockout
// immediately.
const (
	paseLockoutCooldown    = 15 * time.Minute
	paseLockoutMaxCooldown = 4 * time.Hour
)

// PASESessionIDLister is the optional capability of a [SessionRegistry] to
// name its established PASE sessions (secure/operational
// Manager.PASESessionIDs).
type PASESessionIDLister interface {
	PASESessionIDs() []datatype.SessionID
}

// paseSessionExists reports whether the attached session registry holds an
// established PASE session that is not closing. A session whose close the
// bridge has scheduled ([Bridge.paseSessionsCloser]) is closing from that
// moment, as a matter.js session is from initiateClose on
// (packages/protocol/src/session/Session.ts:190-192 `isClosing`, :304-311
// at db91886c), though it stays in the table until the response its close
// follows is out. A registry
// without the capability reports none.
func (b *Bridge) paseSessionExists() bool {
	b.mu.RLock()
	reg := b.sessionRegistry
	b.mu.RUnlock()
	r, ok := reg.(PASESessionIDLister)
	if !ok {
		return false
	}
	ids := r.PASESessionIDs()
	if len(ids) == 0 {
		return false
	}
	return b.gate.anyNotClosing(ids)
}

// recordFailedAttempt counts one failed commissioning attempt and, when the
// count reaches [paseMaxErrors], closes the open commissioning window and
// engages a timed PASE lockout. Mirrors matter.js
// packages/protocol/src/protocol/DeviceCommissioner.ts:181-199 at db91886c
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
// PASE lockout as well, whichever kind of attempt reached it (owner
// decision O-4), and PASE failures on a standing acceptor with no window
// open are counted too — matter.js has no PASE server then. The PASE half
// is counted from the handlePase error path for genuine pairing failures
// only (not missing-handler or state-replay retransmits), an expired
// pairing claim, a repeated PBKDFParamRequest and the peer's failure
// StatusReport; only it moves [contract.MetricPASEFailures].
func (b *Bridge) recordFailedAttempt(ctx context.Context, reason failedAttempt) {
	if reason == attemptPASEPairing {
		b.count(ctx, contract.MetricPASEFailures)
	}
	n, generation := b.gate.countAttempt()
	if b.logger != nil {
		b.logger.Info("matter.commissioning.attempt_failed",
			slog.Int("attempt", int(n)),
			slog.Int("max", paseMaxErrors),
			slog.String("reason", reason.String()))
	}
	if n != paseMaxErrors {
		// Below the cap, or a straggler arriving between the cap and the
		// lockout taking effect. Only the transition to exactly
		// paseMaxErrors engages the lockout, so the close + diagnostic
		// fire once per batch.
		return
	}
	cooldown := b.engagePaseLockout()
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
		Message: "Pairing was locked after too many failed attempts. It unlocks " +
			"again after the lockout period; opening a new pairing window " +
			"unlocks it immediately.",
		Detail: map[string]string{
			"max_errors":       strconv.Itoa(paseMaxErrors),
			"lockout_duration": cooldown.String(),
		},
	})
	if win != nil {
		// EndCommissioning runs the window's restore closure synchronously, and
		// every production restore closure re-attaches the configured PASE
		// acceptor via AttachPaseHandlerProvider — each of
		// which calls resetPaseFailures(). Without this guard that reset
		// clears the lockout we just engaged, so the refusal lives only
		// microseconds and guessing continues at full rate with the backoff
		// streak stuck at 0. Preserve the in-force lockout across the internal
		// restore; a genuine operator-initiated window open takes a different
		// path and still starts clean.
		b.gate.preserveLockout(true)
		// The window the attempts were counted for, not one opened since
		// (DeviceCommissioner.ts:198 at effbe2151).
		win.closeOnly(WindowClosedFailedAttempts, generation)
		b.gate.preserveLockout(false)
	}
}

// engagePaseLockout refuses PASE for a bounded cooldown and returns the
// cooldown that was applied. Consecutive lockouts without an operator
// intervention double it, up to [paseLockoutMaxCooldown], so a host that
// keeps guessing pays an ever-growing price while a genuine operator
// waits the base cooldown at worst.
//
// The failure counter starts over: from here on the cooldown — not the
// counter — is what keeps PASE closed, and the next budget must be a
// full [paseMaxErrors] once it expires.
func (b *Bridge) engagePaseLockout() time.Duration {
	return b.gate.engageLockout(b.clk().Now())
}

// paseLockedOut reports whether PASE is currently refused because the
// brute-force cap fired. Revoking the commissioning window is not enough
// on its own: an uncommissioned bridge keeps a long-lived
// configured-passcode acceptor armed with no window open, so without this
// refusal the guessing continues after the cap.
//
// The refusal expires by itself after the cooldown
// ([Bridge.engagePaseLockout]) — a permanent latch would hand any LAN
// host a pairing kill switch for the daemon's lifetime. Installing a
// fresh acceptor (opening a pairing window) clears it immediately, which
// is the operator-visible way back.
func (b *Bridge) paseLockedOut() bool {
	until := b.gate.lockoutUntil()
	return !until.IsZero() && b.clk().Now().Before(until)
}

// resetPaseFailures clears the per-window PASE state — the failure counter,
// any active lockout and its backoff streak. Called when a fresh PASE
// acceptor is installed ([Bridge.AttachPaseHandlerProvider]) — a
// commissioning-window boundary — so each window gets its own
// [paseMaxErrors] budget and an unlocked PASE path. The unsecured duplicate-detection windows are not window state:
// each lives with its handshake ([unsecuredWindowTable]).
//
// Exception: when the brute-force cap's own RevokeWindow drives the
// re-attach (preserveLockoutOnReset is raised), an in-force lockout and its
// streak are kept. Otherwise the lockout would be cleared the instant it was
// engaged — see [Bridge.recordFailedAttempt].
func (b *Bridge) resetPaseFailures() {
	b.gate.clearCount()
	b.gate.clearLockout()
}
