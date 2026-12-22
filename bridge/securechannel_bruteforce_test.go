// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// White-box tests for the PASE brute-force cap: recordFailedAttempt,
// resetPaseFailures, and paseMaxErrors. Lives in package bridge (not
// bridge_test) so it can call the unexported counter methods directly
// instead of driving them indirectly through dispatchSecureChannel.
// Mirrors matter.js DeviceCommissioner.ts:44, :181-199 at effbe2151
// (MAX_FAILED_COMMISSIONING_ATTEMPTS, #countFailedAttempt) — see
// securechannel.go's recordFailedAttempt doc comment for the full citation.

import (
	"bytes"
	"context"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// newUnstartedBridge builds a bridge without starting its transport. The
// lockout bookkeeping needs no listener, and the receive loop of a started
// bridge blocks in a UDP read, which never counts as durably blocked: a
// synctest bubble around it could not advance its clock.
func newUnstartedBridge(t *testing.T) *Bridge {
	t.Helper()
	b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{
		Listen: "127.0.0.1:0",
	}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return b
}

// openedWindow attaches a fresh CommissioningWindow to b and opens it,
// returning the window for status assertions.
func openedWindow(t *testing.T, b *Bridge) *CommissioningWindow {
	t.Helper()
	w := NewDisarmedWindowForTest()
	b.AttachCommissioningWindow(w)
	if err := w.OpenWindow(context.Background(), core.OpenWindowParams{
		CommissioningTimeoutSeconds: 300,
		Discriminator:               0xABC,
	}); err != nil {
		t.Fatalf("OpenWindow: unexpected error: %v", err)
	}
	if got := w.CurrentWindow(context.Background()).Status; got != admdef.CommissioningWindowStatusEnhancedWindowOpen {
		t.Fatalf("precondition: window Status = %v, want Enhanced (open)", got)
	}
	return w
}

// TestBridge_PaseFailures_RevokesWindowAtCap verifies that recording
// paseMaxErrors consecutive PASE failures revokes the attached
// commissioning window (Status transitions to Closed).
func TestBridge_PaseFailures_RevokesWindowAtCap(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		w := openedWindow(t, b)
		m := &recordingMetrics{}
		b.AttachMetrics(m)

		for range paseMaxErrors {
			b.recordFailedAttempt(context.Background(), attemptPASEPairing)
		}

		if got := w.CurrentWindow(context.Background()).Status; got != admdef.CommissioningWindowStatusWindowNotOpen {
			t.Errorf("Status after %d failures = %v, want Closed (revoked)", paseMaxErrors, got)
		}
		// Every failure counts, the cap engages one lockout.
		if got := m.counter(contract.MetricPASEFailures); got != paseMaxErrors {
			t.Errorf("pase.failures = %d, want %d", got, paseMaxErrors)
		}
		if got := m.counter(contract.MetricPASELockouts); got != 1 {
			t.Errorf("pase.lockouts = %d, want 1", got)
		}
	})
}

// TestBridge_PaseFailures_BelowCapKeepsWindowOpen verifies that
// paseMaxErrors-1 failures do not trip the cap — the window stays open.
func TestBridge_PaseFailures_BelowCapKeepsWindowOpen(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		w := openedWindow(t, b)

		for range paseMaxErrors - 1 {
			b.recordFailedAttempt(context.Background(), attemptPASEPairing)
		}

		if got := w.CurrentWindow(context.Background()).Status; got != admdef.CommissioningWindowStatusEnhancedWindowOpen {
			t.Errorf("Status after %d failures = %v, want Enhanced (still open)", paseMaxErrors-1, got)
		}
	})
}

// TestBridge_PaseFailures_ResetGivesFreshBudget verifies that
// resetPaseFailures (as called by AttachPaseHandlerProvider on a fresh
// acceptor) clears the counter, so a second run of paseMaxErrors-1
// failures after a reset still does not revoke the window — two
// sub-cap bursts around a reset must not sum past the cap.
func TestBridge_PaseFailures_ResetGivesFreshBudget(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		w := openedWindow(t, b)

		for range paseMaxErrors - 1 {
			b.recordFailedAttempt(context.Background(), attemptPASEPairing)
		}
		b.resetPaseFailures()
		for range paseMaxErrors - 1 {
			b.recordFailedAttempt(context.Background(), attemptPASEPairing)
		}

		if got := w.CurrentWindow(context.Background()).Status; got != admdef.CommissioningWindowStatusEnhancedWindowOpen {
			t.Errorf("Status after reset + %d more failures = %v, want Enhanced (fresh budget, still open)", paseMaxErrors-1, got)
		}
	})
}

// TestBridge_PaseFailures_NoWindowIsNilSafe verifies that
// recordFailedAttempt is a no-op (not a panic) when no commissioning
// window is attached — the missing-window guard in recordFailedAttempt
// must short-circuit before touching a nil *CommissioningWindow.
func TestBridge_PaseFailures_NoWindowIsNilSafe(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		if b.CommissioningWindow() != nil {
			t.Fatal("precondition: expected no commissioning window attached")
		}

		for range paseMaxErrors {
			b.recordFailedAttempt(context.Background(), attemptPASEPairing)
		}
	})
}

// countingFailSafeExpirer counts the window's fail-safe expiries.
type countingFailSafeExpirer struct{ n atomic.Int32 }

func (e *countingFailSafeExpirer) ExpireFailSafeArmedOverPASE(context.Context) { e.n.Add(1) }

// ExpireFailSafeOfPASESession implements FailSafeExpirer.
func (e *countingFailSafeExpirer) ExpireFailSafeOfPASESession(context.Context, datatype.SessionID) {
	e.n.Add(1)
}

// ExpireFailSafeOnPASEClosed implements FailSafeExpirer; the lockout
// tests count the window's expiries only.
func (e *countingFailSafeExpirer) ExpireFailSafeOnPASEClosed(context.Context) {}

// TestBridge_PaseLockoutClosesOnlyTheWindow pins that the brute-force
// cap ends the window as the end of commissioning does: a commissioning
// already past PASE keeps its PASE-armed fail-safe and its PASE session,
// so failed handshakes of another party cannot roll its fabric back.
// Mirrors matter.js DeviceCommissioner.ts:181-198 (#countFailedAttempt
// closes the window at MAX_FAILED_COMMISSIONING_ATTEMPTS) and :318-334
// (#closeWindow: no fail-safe, no session close) at effbe2151.
func TestBridge_PaseLockoutClosesOnlyTheWindow(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	w := openedWindow(t, b)
	expirer := &countingFailSafeExpirer{}
	closer := &countingPaseCloser{}
	w.SetFailSafeExpirerForTest(expirer)
	w.SetPaseSessionCloser(closer)

	for range paseMaxErrors {
		b.recordFailedAttempt(context.Background(), attemptPASEPairing)
	}

	if got := w.CurrentWindow(context.Background()).Status; got != admdef.CommissioningWindowStatusWindowNotOpen {
		t.Errorf("window Status = %v, want Closed (ended by the cap)", got)
	}
	if !b.paseLockedOut() {
		t.Error("paseLockedOut = false after the cap")
	}
	if got := expirer.n.Load(); got != 0 {
		t.Errorf("the lockout expired the PASE-armed fail-safe %d time(s), want 0", got)
	}
	if got := closer.calls; got != 0 {
		t.Errorf("the lockout closed the PASE sessions %d time(s), want 0", got)
	}
}

// TestBridge_PaseLockedOutAtCap pins that the cap actually STOPS PASE.
// Revoking the commissioning window is not enough on its own: the
// configured-passcode acceptor is a long-lived fallback that stays armed
// with no window open, and RevokeWindow on a closed window is a no-op —
// so before the latch every paseMaxErrors failures merely reset the
// counter and guessing continued for the daemon's lifetime.
func TestBridge_PaseLockedOutAtCap(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		a := NewPaseAdapter(PaseConfig{Verifier: newVerifierFactory(t, nil)})
		a.setPBKDFParams(failureCountTestIterations, failureCountTestSalt(), 1)
		a.cfg.random = func() [spake2.PBKDFRandomSize]byte { return [spake2.PBKDFRandomSize]byte{0x11} }
		b.attachSharedPaseHandler(a)

		for range paseMaxErrors {
			b.recordFailedAttempt(context.Background(), attemptPASEPairing)
		}
		if !b.paseLockedOut() {
			t.Fatal("paseLockedOut = false at the cap; PASE would keep accepting guesses")
		}

		// A well-formed PBKDFParamRequest must now be dropped without
		// reaching the handler.
		before := b.gate.attempts()
		reqBytes := buildTestPBKDFParamRequest(t, bytes.Repeat([]byte{0x22}, spake2.PBKDFRandomSize))
		if err := b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodePBKDFParamRequest, 9, false, 0), reqBytes); err != nil {
			t.Fatalf("dispatch while locked out: %v", err)
		}
		if got := b.gate.attempts(); got != before {
			t.Errorf("failedAttempts = %d, want %d — a locked-out PASE datagram must not reach the handler", got, before)
		}

		// A fresh acceptor (a new commissioning window) lifts the lock.
		b.attachSharedPaseHandler(a)
		if b.paseLockedOut() {
			t.Fatal("paseLockedOut still true after a fresh acceptor was installed; the operator has no way back")
		}
		if err := b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodePBKDFParamRequest, 10, false, 0), reqBytes); err != nil {
			t.Fatalf("dispatch after re-attach: %v", err)
		}
		if got := b.gate.attempts(); got != 0 {
			t.Errorf("failedAttempts = %d after a valid request on a fresh acceptor, want 0", got)
		}
	})
}

// TestBridge_PaseLockout_SurvivesInternalRestore pins that the lockout the
// cap engages survives the RevokeWindow the cap itself runs. Production
// windows carry a restore closure (the host's verifier installer and
// ephemeral-provider wiring register one) that RevokeWindow runs
// synchronously and that re-attaches the configured PASE acceptor via
// AttachPaseHandlerProvider — which calls resetPaseFailures. Without the
// guard, that reset cleared paseLockoutUntil (and the streak) microseconds
// after engagePaseLockout set them, so guessing continued at full rate with
// the backoff stuck at 0.
//
// The existing cap tests use a basic window (no restore closure), so they
// never exercise the self-unlock. This one registers the production-shape
// restore closure via setRestoreOf.
//
// Bite check: dropping the paseLockoutCloses guard in clearLockout makes the restore closure clear the lockout, so
// paseLockedOut() is false right after the cap and this test fails.
func TestBridge_PaseLockout_SurvivesInternalRestore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newUnstartedBridge(t)

		// The configured acceptor the restore closure re-attaches — the shape
		// of matter_verifier_installer.go's restore, which calls
		// bridge.attachSharedPaseHandler(configured) on window close.
		configured := NewPaseAdapter(PaseConfig{Verifier: newVerifierFactory(t, nil)})
		configured.setPBKDFParams(failureCountTestIterations, failureCountTestSalt(), 1)
		b.attachSharedPaseHandler(configured)

		w := openedWindow(t, b)
		generation, _ := w.windowGeneration()
		if !w.setRestoreOf(generation, func() { b.attachSharedPaseHandler(configured) }) {
			t.Fatal("setRestoreOf: window unexpectedly closed")
		}

		for range paseMaxErrors {
			b.recordFailedAttempt(context.Background(), attemptPASEPairing)
		}

		if !b.paseLockedOut() {
			t.Fatal("paseLockedOut = false after the cap fired with a restore closure registered; the internal restore cleared the lockout it had just engaged, so guessing continues at full rate")
		}
		// The window is revoked; the lockout, not the (now closed) window, is
		// what holds PASE shut.
		if got := w.CurrentWindow(context.Background()).Status; got != admdef.CommissioningWindowStatusWindowNotOpen {
			t.Errorf("window Status = %v, want Closed (revoked by the cap)", got)
		}
		// The backoff streak must survive too — a streak reset to 0 by the
		// restore would restart the doubling from the base cooldown forever.
		b.mu.RLock()
		streak := b.gate.lockoutStreak()
		b.mu.RUnlock()
		if streak != 1 {
			t.Errorf("paseLockoutStreak = %d after the cap, want 1 (the restore reset the backoff)", streak)
		}
	})
}

// TestBridge_PaseInFlightSlotReleasedOnPake1Failure pins that a handshake
// dying before Pake3 releases the single-active-PASE slot. The Pake3
// branch is the only other release, so a failed Pake1 used to hold the
// slot for the full pasePairingTimeout: the operator's immediate retry
// opens a NEW exchange id, is refused as pase_busy, and pairing is
// impossible for up to a minute.
func TestBridge_PaseInFlightSlotReleasedOnPake1Failure(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		a := NewPaseAdapter(PaseConfig{Verifier: newVerifierFactory(t, nil)})
		a.setPBKDFParams(failureCountTestIterations, failureCountTestSalt(), 1)
		a.cfg.random = func() [spake2.PBKDFRandomSize]byte { return [spake2.PBKDFRandomSize]byte{0x11} }
		b.attachSharedPaseHandler(a)

		const firstExchange = uint16(11)
		reqBytes := buildTestPBKDFParamRequest(t, bytes.Repeat([]byte{0x22}, spake2.PBKDFRandomSize))
		if err := b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodePBKDFParamRequest, datatype.ExchangeID(firstExchange), false, 0), reqBytes); err != nil {
			t.Fatalf("dispatch PBKDFParamRequest: %v", err)
		}
		badPake1 := spake2.EncodePake1(make([]byte, 10)) // wrong pA length
		_ = b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodePake1, datatype.ExchangeID(firstExchange), false, 0), badPake1)

		// The commissioner retries on a fresh exchange id.
		if !b.claimPaseInFlight(onExchange(datatype.ExchangeID(firstExchange + 1))) {
			t.Fatal("single-active-PASE slot still held after a failed Pake1; a retry would be refused as pase_busy")
		}
	})
}

// TestBridge_PaseLockoutExpiresOnItsOwn pins that the brute-force refusal
// is a cooldown, not a permanent latch. An uncommissioned bridge answers
// PASE from its configured passcode with no window ever opened, so a
// refusal that only a fresh acceptor could clear let any LAN host disable
// pairing for the daemon's lifetime with paseMaxErrors malformed
// datagrams.
func TestBridge_PaseLockoutExpiresOnItsOwn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newUnstartedBridge(t)

		for range paseMaxErrors {
			b.recordFailedAttempt(context.Background(), attemptPASEPairing)
		}
		if !b.paseLockedOut() {
			t.Fatal("paseLockedOut = false at the cap; PASE would keep accepting guesses")
		}

		// One nanosecond before the cooldown ends PASE is still refused …
		time.Sleep(paseLockoutCooldown - time.Nanosecond)
		if !b.paseLockedOut() {
			t.Fatal("lockout lifted before the cooldown expired")
		}
		// … and the moment it has passed the bridge answers PASE again
		// without any operator action.
		time.Sleep(time.Nanosecond)
		if b.paseLockedOut() {
			t.Fatal("PASE still locked out after the cooldown expired — an unauthenticated peer can disable pairing permanently")
		}
		if got := b.gate.attempts(); got != 0 {
			t.Errorf("failedAttempts = %d after the lockout expired, want 0 — the next window of guesses must start from a full budget", got)
		}
	})
}

// TestBridge_PaseLockoutBacksOffOnRepeatedCaps pins the doubling backoff:
// a host that keeps guessing through the cooldown pays an ever longer
// refusal, capped at paseLockoutMaxCooldown, while the first lockout stays
// short enough for an operator who simply mistyped the code.
func TestBridge_PaseLockoutBacksOffOnRepeatedCaps(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newUnstartedBridge(t)

		trip := func() time.Duration {
			t.Helper()
			start := time.Now()
			for range paseMaxErrors {
				b.recordFailedAttempt(context.Background(), attemptPASEPairing)
			}
			b.mu.RLock()
			until := b.gate.lockoutUntil()
			b.mu.RUnlock()
			return until.Sub(start)
		}

		if got := trip(); got != paseLockoutCooldown {
			t.Errorf("first lockout = %v, want %v", got, paseLockoutCooldown)
		}
		time.Sleep(paseLockoutCooldown)
		if got := trip(); got != 2*paseLockoutCooldown {
			t.Errorf("second lockout = %v, want %v", got, 2*paseLockoutCooldown)
		}
		// Run the streak far past the ceiling; the cooldown must not grow
		// without bound.
		for range 20 {
			time.Sleep(paseLockoutMaxCooldown)
			_ = trip()
		}
		time.Sleep(paseLockoutMaxCooldown)
		if got := trip(); got != paseLockoutMaxCooldown {
			t.Errorf("lockout after a long streak = %v, want the ceiling %v", got, paseLockoutMaxCooldown)
		}

		// Opening a pairing window (a fresh acceptor) clears both the refusal
		// and the accumulated backoff.
		b.AttachPaseHandlerProvider(nil)
		if b.paseLockedOut() {
			t.Fatal("paseLockedOut still true after a fresh acceptor was installed; the operator has no way back")
		}
		if got := trip(); got != paseLockoutCooldown {
			t.Errorf("lockout after an operator intervention = %v, want the base cooldown %v", got, paseLockoutCooldown)
		}
	})
}

// TestBridge_PaseAbortedByPeerStatusReport pins matter.js
// PaseServer.onNewExchange's ChannelStatusResponseError path: the
// commissioner's failure StatusReport on the PASE exchange — chip's answer
// to a Pake2 whose key confirmation fails, i.e. a wrong passcode — counts
// a pairing error and frees the single-active-PASE slot at once, so the
// next attempt is served (TC-CADMIN-1.9). A report on another exchange,
// or a success report, leaves the handshake alone.
func TestBridge_PaseAbortedByPeerStatusReport(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		const exchange = uint16(21)
		if !b.claimPaseInFlight(scKey(datatype.ExchangeID(exchange))) {
			t.Fatal("claim failed")
		}
		failure := secureChannelReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam)
		success := secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)

		_ = b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodeStatusReport, datatype.ExchangeID(exchange+1), false, 0), failure)
		_ = b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodeStatusReport, datatype.ExchangeID(exchange), false, 0), success)
		if b.claimPaseInFlight(onExchange(datatype.ExchangeID(exchange + 2))) {
			t.Fatal("a report on another exchange, or a success report, released the handshake")
		}
		if got := b.gate.attempts(); got != 0 {
			t.Fatalf("failedAttempts = %d before the peer's failure report, want 0", got)
		}
		_ = b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodeStatusReport, datatype.ExchangeID(exchange), false, 0), failure)
		if got := b.gate.attempts(); got != 1 {
			t.Errorf("failedAttempts = %d after the peer's failure report, want 1", got)
		}
		if !b.claimPaseInFlight(onExchange(datatype.ExchangeID(exchange + 2))) {
			t.Fatal("the slot is still held after the commissioner aborted the handshake; its retry would be dropped as busy")
		}
	})
}

// pake3ReplyHandler answers every PASE stage with a StatusReport, as an
// established handshake's last step does.
type pake3ReplyHandler struct{}

func (pake3ReplyHandler) ProcessPBKDFParamRequest([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)}, nil
}

func (pake3ReplyHandler) ProcessPake1([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)}, nil
}

func (pake3ReplyHandler) ProcessPake3([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)}, nil
}

// TestBridge_PaseInFlightSlotReleasedBeforePake3Reply pins that the
// single-active-PASE slot is free by the time the commissioner can read
// the Pake3 reply: a commissioner that closes the PASE session and opens
// the next one at once must not be answered pase_busy (the CI flake of
// node TestSessionAndSubscriptionDiagnostics, 2026-10-14..16).
func TestBridge_PaseInFlightSlotReleasedBeforePake3Reply(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		b.attachSharedPaseHandler(pake3ReplyHandler{})
		peer := memPeer(t, nw)
		defer func() { _ = peer.Close() }()
		src := peer.LocalAddr().(*net.UDPAddr)

		const xid = uint16(21)
		if err := b.dispatchSecureChannel(src, scHdr(), scProto(mrp.SCOpcodePBKDFParamRequest, datatype.ExchangeID(xid), false, 0), nil); err != nil {
			t.Fatalf("PBKDFParamRequest: %v", err)
		}
		buf := make([]byte, 1500)
		_ = peer.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := peer.ReadFromUDP(buf); err != nil {
			t.Fatalf("no PBKDFParamResponse: %v", err)
		}
		b.sc.setPaseStage(paseAwaitPake3)
		done := make(chan error, 1)
		go func() {
			done <- b.dispatchSecureChannel(src, scHdr(), scProto(mrp.SCOpcodePake3, datatype.ExchangeID(xid), false, 0), nil)
		}()
		if _, _, err := peer.ReadFromUDP(buf); err != nil {
			t.Fatalf("no Pake3 reply: %v", err)
		}
		// The reply is read: the slot must already be free.
		if !b.claimPaseInFlight(onExchange(datatype.ExchangeID(xid + 1))) {
			t.Fatal("single-active-PASE slot still held when the Pake3 reply arrived; the next PASE would be refused as pase_busy")
		}
		if err := <-done; err != nil {
			t.Fatalf("Pake3: %v", err)
		}
	})
}
