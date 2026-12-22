// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/clockvar"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/secure/setup"
)

// FailSafeChecker is the pre-open guard CommissioningWindow consults
// before opening a new commissioning window; a window requires one
// ([NewCommissioningWindow]). Matter §11.19.7.1
// requires that OpenCommissioningWindow returns BUSY when a FailSafe is
// already armed by a different commissioner. The bridge wires this to
// GeneralCommissioning so OpenWindow can reject immediately rather than
// overwriting an active commissioning session.
//
// Returning true from FailSafeArmed causes OpenWindow to return
// [core.ErrAdmCommBusy]. Implementations must be goroutine-safe.
type FailSafeChecker interface {
	FailSafeArmed() bool
}

// FailSafeExpirer is what RevokeCommissioning expires the fail-safe
// through (Matter §11.19.8.3 step 1): the fail-safe armed over the PASE
// session, with the rollback its timeout runs; one an administrator armed
// over CASE stays (owner decision 42). The fail-safe's control
// (core.FailSafeControl), which only the party that built the
// GeneralCommissioning server holds, implements it. Implementations must
// be goroutine-safe.
type FailSafeExpirer interface {
	ExpireFailSafeArmedOverPASE(ctx context.Context)
	// ExpireFailSafeOfPASESession is ExpireFailSafeArmedOverPASE for the
	// fail-safe the PASE session id armed; one another session armed stays,
	// also when id has extended it since.
	ExpireFailSafeOfPASESession(ctx context.Context, id datatype.SessionID)
	// ExpireFailSafeOnPASEClosed ends a fail-safe armed over a PASE
	// session the peer closed with CloseSession, with the rollback its
	// timeout runs (matter.js FailsafeContext.ts:77-86 at db91886c); the
	// bridge calls it after it closed that session.
	ExpireFailSafeOnPASEClosed(ctx context.Context)
}

// PaseVerifierInstaller is the optional daemon-side hook CommissioningWindow
// calls when an Enhanced Commissioning Window is opened with a
// commissioner-supplied PAKE passcode verifier (Matter §11.19 / §3.10.5).
// It installs a PASE acceptor built from that verifier for the window
// lifetime — so the bridge accepts PASE against the passcode the
// commissioner chose, not the bridge's configured passcode — and returns a
// restore closure that re-installs the configured acceptor when the window
// closes. Mirrors matter.js AdministratorCommissioningServer
// openCommissioningWindow → PaseServer.fromVerificationValue.
//
// When no installer is wired (Basic Commissioning Window, or no verifier
// supplied), OpenWindow leaves the configured acceptor in place.
//
// The window may close, and another may open with a verifier of its own,
// while InstallVerifier runs. OpenWindow then calls the restore closure at
// once, so a restore leaves an acceptor installed after its own alone.
type PaseVerifierInstaller interface {
	// InstallVerifier installs a window-lifetime PASE acceptor from the
	// 97-byte Matter PAKE passcode verifier (w0 || L) plus the PBKDF
	// iterations + salt the commissioner supplied. Returns a restore
	// closure (re-installs the prior acceptor) or an error if the verifier
	// is malformed.
	InstallVerifier(verifier []byte, iterations uint32, salt []byte) (restore func(), err error)
}

// PaseSessionCloser is the optional host-side hook CommissioningWindow
// calls when it is revoked. Matter §11.19.7.3 step 1 mandates closing any
// open PASE session regardless of window state. A window attached to a
// bridge ([Bridge.AttachCommissioningWindow]) closes the PASE sessions of
// the bridge's session registry by itself, by id, each with a CloseSession
// once it is idle; the hook is for a window used without a bridge, or for
// sessions the host keeps outside that registry. It runs at the revoke —
// after the response when revoked over the PASE session — after the bridge
// closed the PASE sessions idle at that moment. It must not close sessions
// of the bridge's registry: a hook that does closes a session whose
// graceful close is still deferred silently, and a PASE session a new
// commissioning established meanwhile.
//
// Mirrors matter.js
// packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:143-147
// at db91886c (revokeCommissioning: `SessionManager.getPaseSession()` →
// `paseSession.initiateClose()`).
type PaseSessionCloser interface {
	ClosePaseSessions(ctx context.Context) error
}

// CommissioningWindow tracks an open enhanced-commissioning window.
// The bridge owns at most one live window at a time per ADR 0012's
// single-PASE-acceptor design — concurrent windows would require
// multiple verifiers, which is a separate v1.2 extension.
//
// Window state transitions:
//
//	closed → OpenWindow → enhanced
//	enhanced → RevokeWindow → closed (early)
//	enhanced → closeTimer fires → closed (expired)
//
// Each transition fires the transition callbacks (for the WS event publisher
// + the AdministratorCommissioning cluster's WindowStatus attribute)
// and, when set, the `restore` closure the
// [CommissioningWindowOpener.EphemeralProvider] returned at open —
// guaranteeing the bridge's long-lived PASE acceptor is reinstated
// regardless of whether the window closed early or by timeout.
type CommissioningWindow struct {
	// clock times the window (see [CommissioningWindow.SetClock]).
	clock clockvar.Var

	// mu guards the window's state: every field below it. The transition
	// hooks and the restore closure are read under it and run after it is
	// released.
	mu sync.RWMutex
	// blocked, while non-nil, refuses every window ([SetBlocked]).
	blocked        error
	open           bool
	openedAt       time.Time
	timeout        time.Duration
	expiresAt      time.Time
	discriminator  uint16
	durationSec    uint16
	adminFabric    datatype.FabricIndex
	adminFabricSet bool
	adminVendor    datatype.VendorID
	adminVendorSet bool
	// own marks a window the node opened itself ([CommissioningWindow.OpenOwnWindow])
	// rather than an administrator. It is open (IsOpen) but reads as
	// WindowNotOpen on the AdministratorCommissioning cluster, an
	// administrator's window replaces it instead of answering Busy, and
	// RevokeCommissioning closes it. Mirrors matter.js
	// DeviceCommissioner.ts CommissioningWindow.byAdministrator == false.
	own bool
	// closeReason is why the last window closed ([WindowState].CloseReason).
	closeReason WindowCloseReason
	// generation names the window open now, or the last one: it moves on
	// every open — an administrator's window, the node's own, a restart of
	// the node's own — as matter.js makes a new CommissioningWindow object
	// there (packages/protocol/src/protocol/DeviceCommissioner.ts:274-299 at
	// db91886c). The bridge counts a failed commissioning attempt against
	// the window a fail-safe was armed in by it ([Bridge.recordFailedAttempt]).
	generation uint64

	// fabricCounter, when set, gives OpenOwnWindow its default timeout
	// (see [CommissioningWindow.SetFabricCounter]).
	fabricCounter func(context.Context) (int, error)

	// isBasicWindow records whether the window was opened via
	// OpenBasicCommissioningWindow (BC feature). When false, the
	// status reported by CurrentWindow is EnhancedWindowOpen (1);
	// when true, it is BasicWindowOpen (2).
	isBasicWindow bool

	// hasVerifier records whether the current window was opened with a
	// commissioner-supplied PAKE verifier (the Matter cluster Enhanced
	// Commissioning Window path). It distinguishes a true ECW — which the
	// daemon advertises over mDNS with CM=2 — from the REST/operator open
	// (also Enhanced status, but its own passcode, advertised CM=1 by the
	// window opener). See [CommissioningWindow.HasSuppliedVerifier].
	hasVerifier bool

	// jointFabric records that the window is a Joint Fabric
	// administrator's joint commissioning window
	// ([core.OpenWindowParams].JointFabric), advertised CM=3.
	jointFabric bool

	// openedLast is generation as the last deliberate open left it
	// ([CommissioningWindow.lastOpened]).
	openedLast uint64
	// closeTimer fires when the window expires so the bridge auto-
	// reverts to "no PASE acceptor". Cancelled when RevokeWindow
	// closes the window early.
	closeTimer clock.Timer
	// stopped: the bridge stopped ([CommissioningWindow.stopTimer]); no
	// window opens and no timer is armed from then on (review II,
	// R2-P2-stop-02).
	stopped bool

	// restore, when non-nil, is invoked on every window-close
	// transition (early revoke or timer expiry) so the ephemeral
	// PASE adapter the opener installed for the window is replaced
	// by the bridge's long-lived configured acceptor. Nil when the
	// window opened in legacy mode (configured passcode reused —
	// no swap happened).
	restore func()

	// transitions are the callbacks every change of the window's state
	// runs ([CommissioningWindow.OnTransition]), in registration order.
	transitions observe.Listeners[WindowState]
	// log is the logger a transition callback's panic is logged to: the
	// bridge's, set when the window is attached; nil logs to
	// slog.Default.
	log atomic.Pointer[slog.Logger]
	// onStateChanged is the bridge's own transition hook: it reports the
	// AdministratorCommissioning attributes to subscribers
	// (Bridge.AttachCommissioningWindow). Called with the caller's
	// hook, under the same conditions, without the lock.
	onStateChanged func()

	// failSafeChecker is consulted at the start of every OpenWindow call.
	// A currently-armed FailSafe window (set by a prior commissioner)
	// causes OpenWindow to return BUSY rather than overwriting the active
	// commissioning session. [NewCommissioningWindow] refuses a nil one;
	// a zero-value window, which has none, answers every OpenWindow BUSY.
	failSafeChecker FailSafeChecker

	// failSafeExpirer, when non-nil, expires the PASE-armed fail-safe on
	// RevokeWindow ([CommissioningWindowConfig].FailSafeExpirer); nil in unit-test setups that do
	// not exercise the fail-safe path.
	failSafeExpirer FailSafeExpirer

	// paseSessionCloser, when non-nil, is called at the start of
	// RevokeWindow to evict any open PASE session per Matter §11.19.7.3.
	paseSessionCloser PaseSessionCloser
	// sessionOwner, when non-nil, closes the PASE sessions of the bridge
	// the window is attached to. RevokeWindow hands it the run of
	// paseSessionCloser (hostClose), which it calls after it told the
	// sessions' peers with a CloseSession and before it closes them
	// itself. Set by [Bridge.AttachCommissioningWindow].
	sessionOwner func(ctx context.Context)
	// lateSession, when non-nil, closes the PASE session that bridge
	// established last, if it came from the window generation names — or,
	// with earlier, one before it — and ends the fail-safe it armed.
	// RevokeWindow and the end of a failed open call it once the window is
	// closed.
	lateSession func(ctx context.Context, generation uint64, earlier bool)

	// installVerifier, when non-nil, installs a window-lifetime PASE
	// acceptor from a commissioner-supplied PAKE verifier on the Enhanced
	// Commissioning Window path: a host's [PaseVerifierInstaller], or the
	// node's own, which is told the window the verifier is for.
	installVerifier verifierInstall

	// running counts the transitions whose hooks have not finished:
	// taken where the state changes (transitionHooks, under mu), given back
	// when the hooks returned or were dropped (endTransition). settled is
	// closed while it is zero and replaced when it leaves zero; see
	// awaitSettled. transitionGen numbers the transitions taken, and
	// settleWaitGen is the last one a PASE request was let wait for
	// (claimSettleWait).
	running       int
	settled       chan struct{}
	transitionGen uint64
	settleWaitGen uint64
}

// SetClock sets the clock the window's timeout runs on; nil is
// [clock.System]. [Bridge.AttachCommissioningWindow] sets the bridge's.
// A window already open keeps the timer it was opened with.
func (w *CommissioningWindow) SetClock(c clock.Clock) { w.clock.Store(c) }

// CommissioningWindowConfig is a commissioning window's link to the
// node's fail-safe, fixed at construction: no setter replaces it, so no
// caller that reaches the window through the bridge detaches the guard of
// an open or the expiry of a revoke (wave v0.36.0, A66).
type CommissioningWindowConfig struct {
	// FailSafeChecker is consulted at the start of every [OpenWindow]:
	// while it reports an armed fail-safe, OpenWindow returns
	// [core.ErrAdmCommBusy] rather than opening a second window over the
	// commissioning in progress. Required: [NewCommissioningWindow] fails
	// without it ([ErrFailSafeCheckerMissing]), as
	// core.NewAdministratorCommissioning fails without its FailSafeArmed.
	FailSafeChecker FailSafeChecker
	// FailSafeExpirer is what [RevokeWindow] expires a PASE-armed
	// fail-safe through. nil expires nothing.
	FailSafeExpirer FailSafeExpirer
}

// ErrFailSafeCheckerMissing answers [NewCommissioningWindow] with a
// configuration whose FailSafeChecker is nil: OpenWindow's Busy
// pre-condition would be skipped.
var ErrFailSafeCheckerMissing = errors.New("bridge: CommissioningWindow: FailSafeChecker is required: without it a window opens over an armed fail-safe")

// NewCommissioningWindow returns a fresh, closed window linked to the
// fail-safe as cfg says, or [ErrFailSafeCheckerMissing] when
// cfg.FailSafeChecker is nil.
func NewCommissioningWindow(cfg CommissioningWindowConfig) (*CommissioningWindow, error) {
	if cfg.FailSafeChecker == nil {
		return nil, ErrFailSafeCheckerMissing
	}
	return &CommissioningWindow{failSafeChecker: cfg.FailSafeChecker, failSafeExpirer: cfg.FailSafeExpirer}, nil
}

// SetPaseSessionCloser wires (or clears, when nil) the hook called at
// the start of [RevokeWindow] to evict open PASE sessions per Matter
// §11.19.7.3. On a window attached to a bridge the bridge first tells
// each PASE session's peer with a CloseSession, then calls this hook,
// then closes the sessions ([PaseSessionCloser]).
// Safe to call concurrently with [RevokeWindow].
func (w *CommissioningWindow) SetPaseSessionCloser(c PaseSessionCloser) {
	w.mu.Lock()
	w.paseSessionCloser = c
	w.mu.Unlock()
}

// setSessionOwner wires (or clears, when nil) the bridge's own close of
// its PASE sessions; see the sessionOwner and lateSession fields.
func (w *CommissioningWindow) setSessionOwner(closePASE func(ctx context.Context), closeLate func(ctx context.Context, generation uint64, earlier bool)) {
	w.mu.Lock()
	w.sessionOwner, w.lateSession = closePASE, closeLate
	w.mu.Unlock()
}

// SetPaseVerifierInstaller wires (or clears, when nil) the hook that
// installs a window-lifetime PASE acceptor from a commissioner-supplied
// PAKE verifier on the Enhanced Commissioning Window path (see
// [PaseVerifierInstaller]). Safe to call concurrently with [OpenWindow].
func (w *CommissioningWindow) SetPaseVerifierInstaller(i PaseVerifierInstaller) {
	if i == nil {
		w.setVerifierInstall(nil)
		return
	}
	w.setVerifierInstall(func(_ uint64, verifier []byte, iterations uint32, salt []byte) (func(), error) {
		return i.InstallVerifier(verifier, iterations, salt)
	})
}

// verifierInstall installs the PASE acceptor of the window generation
// names ([WindowState].Generation) from an administrator's verifier, and
// returns what ends it with that window ([PaseVerifierInstaller]).
type verifierInstall func(generation uint64, verifier []byte, iterations uint32, salt []byte) (restore func(), err error)

// setVerifierInstall sets the window's installer, nil for none: a host's
// ([CommissioningWindow.SetPaseVerifierInstaller]) or the node's
// (internal/bridgeseam).
func (w *CommissioningWindow) setVerifierInstall(install verifierInstall) {
	w.mu.Lock()
	w.installVerifier = install
	w.mu.Unlock()
}

// Discriminator returns the 12-bit discriminator of the open
// administrator's window: 0 when no window is open, and during the node's
// own window, which an administrator did not open (review II,
// R2-P6-api-0309). Used by the daemon's transition hook to build the CM=2
// commissionable advertisement for an Enhanced Commissioning Window.
func (w *CommissioningWindow) Discriminator() uint16 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if !w.open || w.own {
		return 0
	}
	return w.discriminator
}

// RequestedDurationSeconds returns the duration the currently-open window
// was opened with (0 when closed). It is not a Matter wire attribute — the
// AdministratorCommissioning cluster's WindowStatus carries no duration —
// so it is a sibling accessor rather than part of [CommissioningWindow.CurrentWindow]'s
// snapshot. It exists so a client that rehydrates state after a page
// reload (GET /api/v1/matter/status's commissioning_window_duration_seconds)
// can restore its countdown instead of losing it whenever it re-syncs
// against an already-open window.
func (w *CommissioningWindow) RequestedDurationSeconds() uint16 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if !w.open {
		return 0
	}
	return w.durationSec
}

// Timing returns when the open window was opened, when its timer closes it
// and the timeout it was opened with, all on the window's clock
// ([CommissioningWindow.SetClock]); zero values while no window is open. A
// window the node restarts (OpenOwnWindow on an open own window) reports
// the restart. Unlike [CommissioningWindow.RequestedDurationSeconds] the
// timeout is not clamped to 16 bits, so the node's own 48-hour window
// reads as it runs. matter.js keeps the same three in the window's timer
// (packages/protocol/src/protocol/DeviceCommissioner.ts:289-299 at
// db91886c, `Time.getTimer("Commissioning timeout", timeout ?? …)`).
func (w *CommissioningWindow) Timing() (openedAt, deadline time.Time, timeout time.Duration) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if !w.open {
		return time.Time{}, time.Time{}, 0
	}
	return w.openedAt, w.expiresAt, w.timeout
}

// IsJointFabric reports whether the open window is a joint commissioning
// window (OpenJointCommissioningWindow, connectedhomeip
// CommissioningWindowManager.cpp:413-419 at 6170af84), which the node
// advertises CM=3 (:491).
func (w *CommissioningWindow) IsJointFabric() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.jointFabric
}

// HasSuppliedVerifier reports whether the currently-open window was opened
// with a commissioner-supplied PAKE verifier (a true Matter Enhanced
// Commissioning Window), as opposed to the REST/operator open (also
// Enhanced status but the bridge's own passcode). The daemon advertises
// CM=2 only for the former; the REST path advertises CM=1 via the opener.
func (w *CommissioningWindow) HasSuppliedVerifier() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.hasVerifier
}

// OnTransition registers fn to run on every change of the window's state
// — open and close, whoever caused it — and returns the function that
// removes it.
//
// The callbacks run inline on the transition's goroutine (the opener's,
// the revoker's or the close timer's), without the window's lock, after
// the bridge's own reporting of the AdministratorCommissioning
// attributes, in registration order; a callback that panics is logged
// and the next one still runs (ADR 0025 principles 8 and 10). A second
// registration adds to the first, never replaces it: the node facade
// registers its own at construction, before a host can reach the window
// ([node.Node.Bridge]), so the facade's handling (the PASE acceptor and
// the commissionable record) runs first and a host cannot remove it. A
// nil fn registers nothing; stop is idempotent. Safe to call
// concurrently.
func (w *CommissioningWindow) OnTransition(fn func()) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return w.transitions.Add(func(WindowState) { fn() })
}

// IsOpen reports whether a commissioning window is open, whoever opened it:
// an administrator, the host's opener or the node itself
// ([CommissioningWindow.OpenOwnWindow]). Mirrors matter.js
// DeviceCommissioner.windowStatus, which GeneralCommissioningServer's
// ArmFailSafe guard and AdministratorCommissioningServer.revokeCommissioning
// consult. It implements [core.AnyWindowReporter]; ctx is not read (the
// window is the bridge's own state).
func (w *CommissioningWindow) IsOpen(context.Context) bool { return w.isOpen() }

// isOpen is [CommissioningWindow.IsOpen] for the bridge's own callers.
func (w *CommissioningWindow) isOpen() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.open
}

// windowGeneration returns the generation of the window open now and
// whether one is open; with none open, the last window's.
func (w *CommissioningWindow) windowGeneration() (generation uint64, open bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.generation, w.open
}

// WindowState is a commissioning window read under one lock
// ([CommissioningWindow.Snapshot]).
type WindowState struct {
	// Open and Own: a window is open, and it is the node's own
	// ([CommissioningWindow.OpenOwnWindow]).
	Open, Own bool
	// Generation names the window open now or, with none open, the last
	// one; it moves on every open (an administrator's window, the node's
	// own, a restart of the node's own) and is 0 only before the first.
	Generation uint64
	// Administrator is the AdministratorCommissioning view of the window
	// ([CommissioningWindow.CurrentWindow]).
	Administrator core.WindowStatusSnapshot
	// OpenedAt, Deadline and Timeout are the window's timing
	// ([CommissioningWindow.Timing]); zero while none is open.
	OpenedAt, Deadline time.Time
	Timeout            time.Duration
	// SuppliedVerifier: an administrator opened the window with a PASE
	// verifier of its own ([CommissioningWindow.HasSuppliedVerifier]);
	// JointFabric: it is a joint commissioning window
	// ([CommissioningWindow.IsJointFabric]). Discriminator is the one an
	// administrator's window was opened with, 0 for the node's own
	// ([CommissioningWindow.Discriminator]). Zero while none is open.
	SuppliedVerifier, JointFabric bool
	Discriminator                 uint16
	// CloseReason is why the last window closed, "" before the first
	// close and while a window is open.
	CloseReason WindowCloseReason
}

// WindowCloseReason is why a commissioning window closed. Neither
// reference keeps it: matter.js's #closeWindow logs "No longer
// commissioning" with no reason (DeviceCommissioner.ts:318-334 at
// db91886c); connectedhomeip's Cleanup keeps none, and its delegate's
// OnCommissioningWindowClosed carries none
// (CommissioningWindowManager.cpp:123-152, :598-601 at 6170af84; fact
// note notes/reads/2026-12-14-fact-pairing-report-node.md §1.1). The
// window records it at each caller, for the node's pairing report.
type WindowCloseReason string

// The reasons a window closes.
const (
	// WindowClosedTimeout: the window's timer ran out.
	WindowClosedTimeout WindowCloseReason = "timeout"
	// WindowClosedCommissioned: CommissioningComplete ended it.
	WindowClosedCommissioned WindowCloseReason = "commissioned"
	// WindowClosedFailedAttempts: the failed-attempt limit closed it.
	WindowClosedFailedAttempts WindowCloseReason = "failed-attempts"
	// WindowClosedRevoked: an administrator's RevokeCommissioning.
	WindowClosedRevoked WindowCloseReason = "revoked"
	// WindowClosedReplaced: an administrator's window replaced the
	// node's own.
	WindowClosedReplaced WindowCloseReason = "replaced"
	// WindowClosedByHost: the host closed it (node CloseWindow).
	WindowClosedByHost WindowCloseReason = "host-closed"
	// WindowClosedBlocked: the host blocked commissioning.
	WindowClosedBlocked WindowCloseReason = "blocked"
	// WindowClosedOpenFailed: the open failed after the window opened.
	WindowClosedOpenFailed WindowCloseReason = "open-failed"
	// WindowClosedShutdown: the bridge stopped.
	WindowClosedShutdown WindowCloseReason = "shutdown"
)

// Snapshot is the window under one read lock: whether it is open and the
// node's own, its generation (with none open, the last window's), its
// AdministratorCommissioning view, its timing and what an administrator
// opened it with. Read apart, those could straddle a transition and describe two windows (issue #657).
func (w *CommissioningWindow) Snapshot() WindowState {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.snapshotLocked()
}

// onTransitionState is [CommissioningWindow.OnTransition] with the state
// the transition left, taken under the lock where it changed — not read
// again when the callback runs, when a later transition may have moved it
// (the node's pairing recorder, internal/bridgeseam).
func (w *CommissioningWindow) onTransitionState(fn func(WindowState)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return w.transitions.Add(fn)
}

// snapshotLocked is [CommissioningWindow.Snapshot]; caller holds w.mu.
func (w *CommissioningWindow) snapshotLocked() WindowState {
	st := WindowState{
		Open:          w.open,
		Own:           w.open && w.own,
		Generation:    w.generation,
		Administrator: w.currentWindowLocked(),
	}
	if w.open {
		st.OpenedAt, st.Deadline, st.Timeout = w.openedAt, w.expiresAt, w.timeout
		st.SuppliedVerifier, st.JointFabric = w.hasVerifier, w.jointFabric
		if !w.own {
			st.Discriminator = w.discriminator
		}
	} else {
		st.CloseReason = w.closeReason
	}
	return st
}

// IsOwnWindow reports whether the open window is one the node opened itself
// ([CommissioningWindow.OpenOwnWindow]). A host's transition hook reads it to
// tell the node's own window — commissionable with the configured passcode,
// advertised CM=1 — from an administrator's.
func (w *CommissioningWindow) IsOwnWindow() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.open && w.own
}

// SetFabricCounter wires (or clears, when nil) the fabric count
// [CommissioningWindow.OpenOwnWindow] derives its default timeout from.
// Without it the node counts as uncommissioned. The window asks it once
// per OpenOwnWindow; the node wires the same counter into
// [Bridge.SetFabricCounter], which asks it for every chunk wait claim
// under load, so fn must be cheap — the node's keeps the count until a
// fabric is installed or removed (review II, R2-P7-req-05, decision 280).
func (w *CommissioningWindow) SetFabricCounter(fn func(context.Context) (int, error)) {
	w.mu.Lock()
	w.fabricCounter = fn
	w.mu.Unlock()
}

// Timeouts of a window the node opens itself, matter.js
// DeviceCommissioner.ts #ownWindowTimeout: MAXIMUM_COMMISSIONING_TIMEOUT
// (48 h, Extended Announcement) while the node has no fabric,
// STANDARD_COMMISSIONING_TIMEOUT (15 min) once it has one (Matter §5.4.2.3).
const (
	OwnWindowTimeoutUncommissioned = 48 * time.Hour
	OwnWindowTimeoutCommissioned   = 15 * time.Minute
)

// ErrAdministratorWindowOpen is returned by [CommissioningWindow.OpenOwnWindow]
// while an administrator's window is open: the node's own window never
// replaces one (matter.js DeviceCommissioner #open throws MatterFlowError).
var ErrAdministratorWindowOpen = errors.New("bridge: an administrator's commissioning window is open")

// ErrCommissioningBlocked is wrapped by every window open refused while
// the host has blocked commissioning ([CommissioningWindow.SetBlocked]),
// unless the bridge has stopped: [ErrStopped] comes first (decision 688).
// An AdministratorCommissioning command refused this way answers
// FAILURE: none of the cluster's own statuses means "refused by policy"
// (matter.js AdministratorCommissioningServer.ts: Busy only for a window
// already open, :196; PakeParameterError and InvalidCommand for the
// request, :74-80, :200-209).
var ErrCommissioningBlocked = errors.New("bridge: commissioning is blocked by the host")

// SetBlocked refuses every commissioning window while err is non-nil:
// [CommissioningWindow.OpenOwnWindow] and [CommissioningWindow.OpenWindow]
// return an error wrapping [ErrCommissioningBlocked] and err — after
// [Bridge.Stop], [ErrStopped] first — so the node's own window, a basic
// window, the host's opener and both AdministratorCommissioning commands
// stay closed and no commissionable
// record is advertised; a commissioning under way when the block is set
// ends as RevokeCommissioning ends it — the PASE sessions close, the
// fail-safe armed over PASE expires and an open window is revoked —
// whether or not a window is still open: the window's timer ends the
// window, not the commissioner's session or its fail-safe (review II,
// R2-P3-pase-04). nil lifts the block; nothing reopens by itself here (the
// node facade reopens an uncommissioned node's own window). Paired
// controllers are unaffected: the block concerns new commissioning only.
//
// matter.js has no counterpart; it is a host extension for a node that
// cannot serve the attestation it promised (issue #133,
// BD-Matter-CommissioningBlocked).
func (w *CommissioningWindow) SetBlocked(ctx context.Context, err error) {
	w.mu.Lock()
	w.blocked = err
	w.mu.Unlock()
	if err != nil {
		_ = w.revokeWindow(ctx, WindowClosedBlocked)
	}
}

// openRefusedEarly is the refusal an open answers before it calls out —
// the fabric counter, the fail-safe check: [ErrStopped] when the bridge
// stopped, before [ErrCommissioningBlocked] while commissioning is
// blocked, the order [CommissioningWindow.adminOpenRefusedLocked] applies
// under the lock (stopped > blocked > busy, decision 688); nil otherwise.
func (w *CommissioningWindow) openRefusedEarly() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.stopped {
		return ErrStopped
	}
	return w.blockedLocked()
}

// blockedLocked is the refusal while commissioning is blocked, nil
// otherwise, for a caller that holds w.mu: the open paths read it again in
// the critical section that sets open, so a block set while they called
// out — the fabric counter, the fail-safe check — still refuses them
// (review II, R2-P6-fsm-0305).
func (w *CommissioningWindow) blockedLocked() error {
	if w.blocked == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrCommissioningBlocked, w.blocked)
}

// OpenOwnWindow opens the node's own commissioning window — the window an
// uncommissioned node opens at start, or one the application opens — for
// timeout, or, when timeout is 0, for 48 h while the node has no fabric and
// 15 min once it has one. Invoked again while the node's own window is open,
// it restarts it. It is closed by its timer, by CommissioningComplete
// ([CommissioningWindow.EndCommissioning]) and by RevokeCommissioning; an
// administrator's OpenCommissioningWindow replaces it instead of answering
// Busy. The AdministratorCommissioning attributes keep reading
// WindowNotOpen, which matter.js keeps for administrator windows only.
//
// The window owns no PASE acceptor and no advertisement: the transition hook
// ([CommissioningWindow.OnTransition]) fires on open and close, and the
// host attaches its configured-passcode acceptor and announces CM=1 while
// [CommissioningWindow.IsOwnWindow] holds, as matter.js
// DeviceCommissioner.allowBasicCommissioning sets the PASE commissioner and
// enters commissioning mode.
//
// Mirrors matter.js packages/protocol/src/protocol/DeviceCommissioner.ts
// (allowBasicCommissioning without byAdministrator, #ownWindowTimeout) and
// packages/node/src/behavior/system/commissioning/CommissioningServer.ts
// enterCommissionableMode.
func (w *CommissioningWindow) OpenOwnWindow(ctx context.Context, timeout time.Duration) error {
	return w.openOwnWindow(ctx, timeout, false, nil)
}

// lastOpened is the generation of the window opened last, the ones the
// node brought back by itself after the attempt cap left out; 0 for none.
func (w *CommissioningWindow) lastOpened() uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.openedLast
}

// openOwnWindow is [CommissioningWindow.OpenOwnWindow] that hands opened,
// when set, the generation of the window it opens, under w.mu where the
// window opens: whoever reads that generation from the window afterwards
// finds what opened recorded for it. The node binds a basic window's
// credentials to its window with it (internal/bridgeseam). opened takes no
// lock and calls nothing of the window. keepLockout: the node brings its
// window back after the attempt cap closed another one, which leaves the
// lockout of those attempts in force.
func (w *CommissioningWindow) openOwnWindow(ctx context.Context, timeout time.Duration, keepLockout bool, opened func(generation uint64)) error {
	if err := w.openRefusedEarly(); err != nil {
		return err
	}
	w.mu.RLock()
	counter := w.fabricCounter
	w.mu.RUnlock()
	if timeout <= 0 {
		timeout = OwnWindowTimeoutUncommissioned
		if counter != nil {
			if n, err := counter(ctx); err == nil && n > 0 {
				timeout = OwnWindowTimeoutCommissioned
			}
		}
	}

	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return ErrStopped
	}
	// The block is read again where the window opens: a SetBlocked since
	// the check above found no window to revoke (review II,
	// R2-P6-fsm-0305).
	if err := w.blockedLocked(); err != nil {
		w.mu.Unlock()
		return err
	}
	if w.open && !w.own {
		w.mu.Unlock()
		return ErrAdministratorWindowOpen
	}
	if w.closeTimer != nil {
		// A restart: the old timer must not close the new window, and no
		// close is reported.
		w.closeTimer.Stop()
	}
	w.open = true
	w.own = true
	w.generation++
	if !keepLockout {
		w.openedLast = w.generation
	}
	if opened != nil {
		opened(w.generation)
	}
	w.openedAt = w.clock.Load().Now()
	w.timeout = timeout
	w.expiresAt = w.openedAt.Add(timeout)
	w.durationSec = uint16(min(timeout/time.Second, 1<<16-1)) //nolint:gosec // clamped to uint16
	var timer clock.Timer
	timer = w.clock.Load().AfterFunc(timeout, func() {
		w.mu.Lock()
		if w.closeTimer != timer {
			// Restarted or closed since.
			w.mu.Unlock()
			return
		}
		hook, restore := w.closeLocked(WindowClosedTimeout)
		w.mu.Unlock()
		runClose(hook, restore)
	})
	w.closeTimer = timer
	hook := w.transitionHooks()
	w.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

// adminOpenRefusedLocked is why an administrator's window cannot open
// now: the bridge stopped ([ErrStopped]), commissioning is blocked
// ([ErrCommissioningBlocked], read again here, R2-P6-fsm-0305) or an
// administrator's window is open (Busy); nil when it can. Caller holds
// w.mu.
func (w *CommissioningWindow) adminOpenRefusedLocked() error {
	switch {
	case w.stopped:
		return ErrStopped
	case w.blocked != nil:
		return w.blockedLocked()
	case w.open && !w.own:
		return core.ErrAdmCommBusy
	}
	return nil
}

// stopTimer stops the window's expiry timer, own or administrator, and
// clears the window's state without firing its hooks or its restore:
// [Bridge.Stop] calls it so no timer stays armed on the bridge's clock
// after Stop (ADR 0026 P5), and no reader sees an open window on a stopped
// bridge (review II, N-life-3). An expiry the window would have had is not
// run. The bridge is single-run: from then on OpenOwnWindow and OpenWindow
// return [ErrStopped] and arm nothing (review II, R2-P2-stop-02).
func (w *CommissioningWindow) stopTimer() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	// closeLocked stops the timer (a callback already running sees it is
	// stale); what it returns for the transition is not run, and the
	// transition is given back.
	_, _ = w.closeLocked(WindowClosedShutdown)
	w.endTransitionLocked()
}

// closeLocked closes the window for reason and returns what the
// transition fires: the hooks and the restore closure of the opener.
// Caller holds w.mu.
func (w *CommissioningWindow) closeLocked(reason WindowCloseReason) (hook, restore func()) {
	w.closeReason = reason
	w.open = false
	w.own = false
	w.adminFabricSet = false
	w.adminVendorSet = false
	w.isBasicWindow = false
	w.hasVerifier = false
	w.jointFabric = false
	if w.closeTimer != nil {
		w.closeTimer.Stop()
		w.closeTimer = nil
	}
	hook = w.transitionHooks()
	restore = w.restore
	w.restore = nil
	return hook, restore
}

// runClose runs what [CommissioningWindow.closeLocked] returned, outside the
// lock: the restore first, so the hook sees the host's standing acceptor.
func runClose(hook, restore func()) {
	if hook != nil {
		// Deferred, so a restore that panics still runs the hooks and
		// gives the transition back ([CommissioningWindow.awaitSettled]).
		defer hook()
	}
	if restore != nil {
		restore()
	}
}

// The window is the AdministratorCommissioning server's controller and
// reports a window the node opened itself: a signature drift of either
// interface would drop the capability without a compile error.
var (
	_ core.WindowController  = (*CommissioningWindow)(nil)
	_ core.AnyWindowReporter = (*CommissioningWindow)(nil)
)

// CurrentWindow implements [core.WindowController]. Returns the
// snapshot the AdministratorCommissioning cluster reads attributes
// from. ctx is not read: the snapshot is the bridge's own state.
func (w *CommissioningWindow) CurrentWindow(context.Context) core.WindowStatusSnapshot {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.currentWindowLocked()
}

// currentWindowLocked is [CommissioningWindow.CurrentWindow] for a caller
// that holds w.mu.
func (w *CommissioningWindow) currentWindowLocked() core.WindowStatusSnapshot {
	if !w.open || w.own {
		// The node's own window is not an administrator's: matter.js keeps
		// AdministratorCommissioning state.windowStatus for those only.
		return core.WindowStatusSnapshot{
			Status:            admdef.CommissioningWindowStatusWindowNotOpen,
			AdminFabricIsNull: true,
			AdminVendorIsNull: true,
		}
	}
	// Derive window status from the mode the window was opened in.
	// matter.js AdministratorCommissioningServer.ts:202 at db91886c
	// (#windowOpened) sets state.windowStatus to what its caller passes:
	// BasicWindowOpen (2) for a basic window (:126) and EnhancedWindowOpen
	// (1) for an enhanced one (:108-112).
	status := admdef.CommissioningWindowStatusEnhancedWindowOpen
	if w.isBasicWindow {
		status = admdef.CommissioningWindowStatusBasicWindowOpen
	}
	snap := core.WindowStatusSnapshot{
		Status: status,
	}
	if w.adminFabricSet {
		snap.AdminFabricIndex = w.adminFabric
	} else {
		snap.AdminFabricIsNull = true
	}
	if w.adminVendorSet {
		snap.AdminVendorID = w.adminVendor
	} else {
		snap.AdminVendorIsNull = true
	}
	return snap
}

// OpenWindow implements [core.WindowController]. The cluster command
// path supplies the [core.OpenWindowParams]. For an enhanced window (a
// PAKE passcode verifier, not a basic window) the attached
// [PaseVerifierInstaller] installs a PASE acceptor built from that
// verifier before OpenWindow returns, and the configured acceptor is
// restored when the window closes; a basic window, or one opened with
// no installer attached, keeps the configured passcode.
//
// A second OpenWindow while one is already live returns BUSY per
// Matter §11.19.7.1.
//
// Opening a window arms no fail-safe (owner decision 47): the
// commissioner's ArmFailSafe or the 60 s arm of its PASE session
// (core.FailSafeControl.ArmOnPaseSession) does, as in matter.js.
func (w *CommissioningWindow) OpenWindow(ctx context.Context, params core.OpenWindowParams) error {
	_, err := w.openWindow(ctx, params)
	return err
}

// openWindow is [CommissioningWindow.OpenWindow] that names the window it
// opened, for a caller with something left to do to that window alone.
func (w *CommissioningWindow) openWindow(ctx context.Context, params core.OpenWindowParams) (generation uint64, err error) {
	if err := w.openRefusedEarly(); err != nil {
		return 0, err
	}
	// Reject if a FailSafe from a prior commissioning session is still
	// armed. Opening a window while another commissioner's FailSafe is
	// active would overwrite its state; return BUSY instead. The checker
	// is called without the window's lock; a window without one (the
	// zero value) fails closed.
	w.mu.RLock()
	checker := w.failSafeChecker
	w.mu.RUnlock()
	if checker == nil || checker.FailSafeArmed() {
		return 0, core.ErrAdmCommBusy
	}

	w.mu.Lock()
	if err := w.adminOpenRefusedLocked(); err != nil {
		w.mu.Unlock()
		return 0, err
	}
	maxTimeout := uint32(commissioningWindowMaxSec)
	if params.IsUncommissioned {
		// Uncommissioned devices (no fabric installed yet) MAY use an
		// extended 48-h window per Matter §11.19.8.1. The cap on the
		// command follows connectedhomeip:
		// src/app/server/CommissioningWindowManager.cpp:318-330 at
		// 6170af84 (MaxCommissioningTimeout: 48 h while the fabric table
		// is empty, under CHIP_DEVICE_CONFIG_EXT_ADVERTISING, else 15
		// min), which
		// src/app/clusters/administrator-commissioning-server/AdministratorCommissioningLogic.cpp:65,
		// :95 apply. matter.js caps the command at
		// maximumCommissioningTimeout
		// (packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:229-239
		// at db91886c), the 15-minute STANDARD_COMMISSIONING_TIMEOUT by
		// default (:286); its 48 h belong to the window the node opens
		// itself (packages/protocol/src/protocol/DeviceCommissioner.ts:344-349).
		// Commissioned bridges use the standard 900-s cap.
		maxTimeout = commissioningWindowMaxSecUncommissioned
	}
	if uint32(params.CommissioningTimeoutSeconds) < 180 || uint32(params.CommissioningTimeoutSeconds) > maxTimeout {
		w.mu.Unlock()
		return 0, ErrCommissioningWindowDurationInvalid
	}
	var replaced func()
	if w.open {
		// An administrator's window replaces the one the node opened itself
		// (matter.js DeviceCommissioner #open with byAdministrator: the
		// node's window is closed — PASE commissioner removed, commissioning
		// mode exited — before the administrator's opens). The close's
		// hooks run before the open's, below.
		hook, restore := w.closeLocked(WindowClosedReplaced)
		replaced = func() { runClose(hook, restore) }
	}
	w.open = true
	w.generation++
	w.openedLast = w.generation
	w.discriminator = params.Discriminator
	w.durationSec = params.CommissioningTimeoutSeconds
	w.openedAt = w.clock.Load().Now()
	w.timeout = time.Duration(params.CommissioningTimeoutSeconds) * time.Second
	w.expiresAt = w.openedAt.Add(w.timeout)
	// Persist admin fabric / vendor metadata so the cluster can
	// reflect them via AdminFabricIndex / AdminVendorId attributes
	// per Matter §11.19.5.2.
	w.isBasicWindow = params.IsBasicWindow
	w.hasVerifier = !params.IsBasicWindow && len(params.PAKEPasscodeVerifier) > 0
	w.jointFabric = params.JointFabric && w.hasVerifier
	if params.AdminFabricIndex != 0 {
		w.adminFabric = params.AdminFabricIndex
		w.adminFabricSet = true
	}
	if params.AdminVendorID != 0 {
		w.adminVendor = params.AdminVendorID
		w.adminVendorSet = true
	}
	hook := w.transitionHooks()
	var timer clock.Timer
	timer = w.clock.Load().AfterFunc(time.Duration(params.CommissioningTimeoutSeconds)*time.Second, func() {
		w.mu.Lock()
		if w.closeTimer != timer {
			// Closed (or replaced) since.
			w.mu.Unlock()
			return
		}
		closeHook, restore := w.closeLocked(WindowClosedTimeout)
		w.mu.Unlock()
		runClose(closeHook, restore)
	})
	w.closeTimer = timer
	generation = w.generation
	w.mu.Unlock()
	// The open's transition is given back however OpenWindow leaves: by its
	// hooks when they run, and otherwise here — after a failed install's
	// revoke, so the window does not read as settled between the open and
	// that revoke's close, and after a panic in replaced or the installer.
	hookRan := false
	defer func() {
		if !hookRan {
			w.endTransition()
		}
	}()
	if replaced != nil {
		replaced()
	}
	if err := w.installSuppliedVerifier(ctx, params, generation); err != nil {
		return 0, err
	}

	hookRan = true
	hook()
	return generation, nil
}

// installSuppliedVerifier is OpenWindow's install of the window's PASE
// acceptor when an administrator supplied a verifier; a failed install
// revokes the window and returns the error. generation names the window
// the verifier is for; when it is no longer the open one — revoked or run
// out since, another administrator's possibly open in its place — nothing
// is installed or revoked, and the open answers as if its window closed
// right after.
func (w *CommissioningWindow) installSuppliedVerifier(ctx context.Context, params core.OpenWindowParams, generation uint64) error {
	// Enhanced Commissioning Window: install a PASE acceptor built from the
	// commissioner-supplied PAKE verifier for the window lifetime, so PASE
	// runs against the passcode the commissioner chose (not the bridge's
	// configured passcode). Mirrors matter.js
	// AdministratorCommissioningServer.openCommissioningWindow →
	// PaseServer.fromVerificationValue. The install happens before OpenWindow
	// returns — the cluster InvokeResponse, and therefore the commissioner's
	// first PASE datagram, come after — and the configured acceptor is
	// restored on close via setRestoreOf (both the timer and RevokeWindow fire
	// w.restore). Basic windows and the REST/local passcode path carry no
	// verifier and keep the configured acceptor untouched.
	w.mu.RLock()
	install, current := w.installVerifier, w.open && w.generation == generation
	w.mu.RUnlock()
	if install != nil && current && !params.IsBasicWindow && len(params.PAKEPasscodeVerifier) > 0 {
		restore, err := install(generation, params.PAKEPasscodeVerifier, params.Iterations, params.Salt)
		if err != nil {
			// The open's hooks are not run; its transition is given back
			// once the close below returned (the deferred give-back).
			// The window is useless without the acceptor — close it to avoid a
			// dangling open state, then surface the error to the cluster
			// handler. No lock spans the open and this close: a PASE
			// session established against the window meanwhile — the
			// commissioner's fail-safe was checked before the open, outside
			// w.mu — goes with the window; nobody gains a session the
			// failed open promised (review II, N-noc-5).
			w.closeFailedOpen(ctx, generation)
			return fmt.Errorf("install PASE verifier: %w", err)
		}
		if !w.setRestoreOf(generation, restore) {
			// The window closed meanwhile, and another may have opened —
			// restore inline so the verifier acceptor never lingers past
			// its window.
			restore()
		}
	}
	return nil
}

// setRestoreOf records the closure invoked on every close transition of
// the window generation names, so the PASE acceptor its opener installed
// is replaced by the bridge's long-lived configured one regardless of which
// path closes the window. Called by the opener immediately after the
// successful open.
//
// Returns false if that window has closed since — its timer, a revoke —
// whether or not another one opened, so the caller can revert the swap
// itself.
func (w *CommissioningWindow) setRestoreOf(generation uint64, restore func()) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.open || w.generation != generation {
		return false
	}
	w.restore = restore
	return true
}

// RevokeWindow implements [core.WindowController]. Per Matter §11.19.7.3
// step 1, any open PASE session is evicted first — by the host's
// [PaseSessionCloser] when one is wired, and by the bridge the window is
// attached to, which owns the sessions — regardless of whether a
// commissioning window is open. Then the window is closed (if open) and
// the transition hook fires.
func (w *CommissioningWindow) RevokeWindow(ctx context.Context) error {
	return w.revokeWindow(ctx, WindowClosedRevoked)
}

// expirePASEFailSafe ends the fail-safe armed over PASE, with its
// rollback.
func (w *CommissioningWindow) expirePASEFailSafe(ctx context.Context) {
	w.mu.RLock()
	expirer := w.failSafeExpirer
	w.mu.RUnlock()
	if expirer != nil {
		expirer.ExpireFailSafeArmedOverPASE(context.WithoutCancel(ctx))
	}
}

// expireFailSafeOf ends the fail-safe the PASE session id armed, with its
// rollback.
func (w *CommissioningWindow) expireFailSafeOf(ctx context.Context, id datatype.SessionID) {
	w.mu.RLock()
	expirer := w.failSafeExpirer
	w.mu.RUnlock()
	if expirer != nil {
		expirer.ExpireFailSafeOfPASESession(context.WithoutCancel(ctx), id)
	}
}

// closeFailedOpen ends the window generation names, whose open failed after
// it opened: the window closes, then the PASE session established in it, if
// any, and the fail-safe that session armed. Whether the window is still
// open is decided in the lock hold that closes it, before anything else is
// touched: once it closed, nothing is, whoever's window is open now, and a
// session of a window opened after the close stays with its fail-safe.
//
// The host's [PaseSessionCloser] names no window. It runs only while no
// other one was opened.
func (w *CommissioningWindow) closeFailedOpen(ctx context.Context, generation uint64) {
	w.mu.Lock()
	if !w.open || w.generation != generation {
		w.mu.Unlock()
		return
	}
	hook, restore := w.closeLocked(WindowClosedOpenFailed)
	late := w.lateSession
	w.mu.Unlock()
	// Deferred: a restore or hook that panics leaves no session either.
	defer func() {
		if late != nil {
			late(ctx, generation, false)
		}
		w.mu.RLock()
		closer, latest := w.paseSessionCloser, w.generation == generation
		w.mu.RUnlock()
		if closer != nil && latest {
			_ = closer.ClosePaseSessions(context.WithoutCancel(ctx))
		}
	}()
	runClose(hook, restore)
}

// revokeWindow is [CommissioningWindow.RevokeWindow] closing for reason.
func (w *CommissioningWindow) revokeWindow(ctx context.Context, reason WindowCloseReason) error {
	// Matter §11.19.7.3 step 1: close any open PASE session before
	// touching window state. Mirrors matter.js
	// packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:143-147
	// at db91886c (revokeCommissioning, step 1: getPaseSession() →
	// paseSession.initiateClose()).
	//
	// The bridge the window is attached to closes each PASE session of
	// its registry once it is idle, by id, as matter.js's
	// paseSession.initiateClose defers the close until the session's
	// exchanges end (NodeSession deferredClose) — revoked over the PASE
	// session itself, after the command's response is acknowledged
	// (closing first left the RevokeCommissioning unanswered, TC-CADMIN-1.10
	// step 9) — each with a CloseSession first; see
	// [Bridge.closePASESessionsOnRevoke]. Then the host's closer runs, for
	// sessions outside the bridge's registry: at the revoke, after the
	// response when revoked over PASE.
	w.mu.RLock()
	closer := w.paseSessionCloser
	owner := w.sessionOwner
	w.mu.RUnlock()
	if owner != nil {
		owner(ctx)
	}
	if closer != nil {
		hostClose := func() { _ = closer.ClosePaseSessions(context.WithoutCancel(ctx)) }
		if !contract.SubjectOf(ctx).IsPASE() || !im.DeferAfterResponse(ctx, hostClose) {
			hostClose()
		}
	}

	// Matter §11.19.7.3 step 1 also expires the fail-safe the PASE
	// session holds, before the window-state check, with the rollback its
	// timeout runs — an aborted commissioning's fabric does not survive
	// the revoke (TC-CGEN-2.4) and the next OpenCommissioningWindow is not
	// Busy. A fail-safe an administrator armed over CASE is left alone
	// (owner decision 42; core.FailSafeControl.ExpireFailSafeArmedOverPASE
	// names where matter.js and connectedhomeip differ).
	w.expirePASEFailSafe(ctx)

	// A pairing that completed since step 1 left a session: it goes once
	// the window is closed and no further one can complete, with the
	// fail-safe it armed.
	w.mu.Lock()
	generation, late := w.generation, w.lateSession
	defer func() {
		if late != nil {
			late(ctx, generation, true)
		}
	}()
	if !w.open {
		w.mu.Unlock()
		// Idempotent — internal Bridge.RevokeWindow is callable from
		// timer expiry, shutdown path, and the cluster wire handler.
		// The wire-layer WindowNotOpenError check (Matter §11.19.8.3 Step 2)
		// lives in cluster/core/administrator_commissioning.go so the cluster server
		// can still call this method for PASE teardown without surfacing an
		// error on a no-op revoke.
		return nil
	}
	hook, restore := w.closeLocked(reason)
	w.mu.Unlock()
	runClose(hook, restore)
	return nil
}

// EphemeralCredentials are the freshly-generated credentials for one
// commissioning window. The daemon-side [EphemeralProvider] builds
// them against a random salt + the configured iteration count and
// installs the corresponding PASE adapter into the bridge for the
// window's lifetime.
//
// Restore is invoked exactly once per successful generation, after
// the window closes (early revoke or timer expiry), so the bridge's
// long-lived configured PASE acceptor is re-armed. The opener wires
// it via [CommissioningWindow.setRestoreOf] so both close paths fire
// it deterministically.
type EphemeralCredentials struct {
	Discriminator uint16
	Passcode      uint32
	Restore       func()
}

// EphemeralProvider is the daemon-side hook the
// [CommissioningWindowOpener] consumes when ephemeral mode is wired.
// `GenerateAndInstall` MUST: (1) compute a fresh Spake2+ verifier
// against a random passcode + salt, (2) install the resulting PASE
// adapter on the bridge — taking precedence over the configured
// long-lived adapter — and (3) return a Restore closure that re-arms
// the previous adapter on window close.
//
// Returning an error aborts the open: no swap happened, no Restore
// is owed. The opener never invokes Restore on the error path.
type EphemeralProvider interface {
	GenerateAndInstall(ctx context.Context) (EphemeralCredentials, error)
}

// CommissioningWindowOpener is the
// [handlers.MatterCommissioningOpener]-compatible REST adapter the
// daemon wires into [rest.Deps.MatterCommissioningOpener].
//
// Two operating modes:
//
//   - Configured mode (default): the bridge's PASE acceptor is open
//     against the configured passcode/discriminator. "Opening a
//     window" advertises that pair, returns the QR + manual code,
//     and starts the duration timer. Used by ops who want a fixed
//     pairing pad.
//   - Ephemeral mode (when [SetEphemeralProvider] is wired): each
//     OpenCommissioningWindow generates a fresh discriminator +
//     passcode + Spake2+ verifier, swaps them into the bridge's
//     PASE adapter for the window duration, and reverts on close.
//     Recommended for production: the configured passcode never
//     leaves the bridge process and pairing codes auto-rotate.
type CommissioningWindowOpener struct {
	window        *CommissioningWindow
	discriminator uint16
	passcode      uint32
	vendorID      datatype.VendorID
	productID     uint16

	// mu guards ephemeral.
	mu        sync.Mutex
	ephemeral EphemeralProvider
}

// NewCommissioningWindowOpener wires the opener against an existing
// window controller and the bridge's setup-payload parameters.
func NewCommissioningWindowOpener(w *CommissioningWindow, discriminator uint16, passcode uint32, vendorID datatype.VendorID, productID uint16) *CommissioningWindowOpener {
	return &CommissioningWindowOpener{
		window:        w,
		discriminator: discriminator,
		passcode:      passcode,
		vendorID:      vendorID,
		productID:     productID,
	}
}

// SetEphemeralProvider wires (or clears, when nil) the per-window
// credential generator. When set, the next call to
// [OpenCommissioningWindow] generates fresh credentials and installs
// a window-scoped PASE adapter on the bridge instead of reusing the
// configured one.
//
// Safe to call concurrently with [OpenCommissioningWindow]; the
// switch is observed atomically per call.
func (o *CommissioningWindowOpener) SetEphemeralProvider(p EphemeralProvider) {
	if o == nil {
		return
	}
	o.mu.Lock()
	o.ephemeral = p
	o.mu.Unlock()
}

func (o *CommissioningWindowOpener) snapshotEphemeral() EphemeralProvider {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.ephemeral
}

// OpenCommissioningWindowResult is the value the REST handler
// returns. Mirrors `handlers.MatterCommissioningWindowResult`
// without the import cycle.
type OpenCommissioningWindowResult struct {
	Discriminator   uint16
	Passcode        uint32
	DurationSeconds uint16
	QRCode          string
	ManualCode      string
}

// OpenCommissioningWindow generates the setup-payload artifacts and
// kicks the underlying [CommissioningWindow] into the open state.
// Returns a [ErrCommissioningWindowAlreadyOpen]-style error when a
// window is already live; the REST handler maps it to 409 Conflict.
//
// In ephemeral mode the call generates fresh credentials before
// touching the window. Failure paths after a successful generation
// invoke the Restore closure so the bridge's long-lived PASE adapter
// is re-armed even if the QR/manual code build or the window OpenWindow
// rejects later.
func (o *CommissioningWindowOpener) OpenCommissioningWindow(ctx context.Context, durationSeconds uint16) (OpenCommissioningWindowResult, error) {
	if o == nil || o.window == nil {
		return OpenCommissioningWindowResult{}, ErrCommissioningWindowNotConfigured
	}

	disc := o.discriminator
	pass := o.passcode
	var restore func()

	if provider := o.snapshotEphemeral(); provider != nil {
		creds, err := provider.GenerateAndInstall(ctx)
		if err != nil {
			return OpenCommissioningWindowResult{}, fmt.Errorf("ephemeral credentials: %w", err)
		}
		disc = creds.Discriminator
		pass = creds.Passcode
		restore = creds.Restore
	}

	if pass == 0 {
		if restore != nil {
			restore()
		}
		return OpenCommissioningWindowResult{}, ErrCommissioningWindowNotConfigured
	}

	generation, err := o.window.openWindow(ctx, core.OpenWindowParams{
		CommissioningTimeoutSeconds: durationSeconds,
		Discriminator:               disc,
	})
	if err != nil {
		if restore != nil {
			restore()
		}
		if errors.Is(err, core.ErrAdmCommBusy) {
			return OpenCommissioningWindowResult{}, ErrCommissioningWindowAlreadyOpen
		}
		return OpenCommissioningWindowResult{}, err
	}

	// Wire restore so both window-close paths (RevokeWindow + timer
	// expiry) re-arm the configured PASE adapter. setRestoreOf returns
	// false if the window flipped closed already (lost the race with
	// the timer); restore inline in that case so we never leak the
	// ephemeral adapter.
	if restore != nil {
		if !o.window.setRestoreOf(generation, restore) {
			restore()
		}
	}

	qr, err := setup.QRCode(setup.Payload{
		Version:       0,
		VendorID:      o.vendorID,
		ProductID:     o.productID,
		Discriminator: disc,
		Passcode:      pass,
		DiscoveryCaps: setup.DiscoveryOnIP,
	})
	if err != nil {
		// Best-effort: close the window so the daemon doesn't dangle
		// a half-open state. The close itself fires the restore.
		o.window.closeFailedOpen(ctx, generation)
		return OpenCommissioningWindowResult{}, err
	}
	manual, err := setup.ManualCode(disc, pass)
	if err != nil {
		o.window.closeFailedOpen(ctx, generation)
		return OpenCommissioningWindowResult{}, err
	}
	return OpenCommissioningWindowResult{
		Discriminator:   disc,
		Passcode:        pass,
		DurationSeconds: durationSeconds,
		QRCode:          qr,
		ManualCode:      manual,
	}, nil
}

// RandomDiscriminator returns a uniformly-random 12-bit discriminator
// suitable for a Matter setup payload. The Matter spec (§5.1.1.1.2)
// reserves no specific values, so any 0..0xFFF is legal.
func RandomDiscriminator() (uint16, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, fmt.Errorf("rand discriminator: %w", err)
	}
	return binary.BigEndian.Uint16(b[:]) & 0x0FFF, nil
}

// maxPasscodeDraws bounds the candidates of one [RandomPasscode]: about
// three in four are valid, so running out means a broken random source.
// matter.js packages/protocol/src/session/pase/PaseClient.ts:33 at effbe2151
// (MAX_PASSCODE_GENERATION_ATTEMPTS).
const maxPasscodeDraws = 100

// RandomPasscode returns a passcode drawn uniformly from the valid ones
// ([setup.IsValidPasscode]): 1..99999998 without the all-same-digit
// values, 12345678 and 87654321. A candidate is 27 random bits, and one
// that is not valid is drawn again, never reduced into the range: a
// remainder would make the low values more likely. Mirrors matter.js
// packages/protocol/src/session/pase/PaseClient.ts:55-67 at effbe2151
// (generateRandomPasscode).
func RandomPasscode() (uint32, error) { return drawPasscode(rand.Reader) }

// drawPasscode is [RandomPasscode] on the random bytes of r.
func drawPasscode(r io.Reader) (uint32, error) {
	var b [4]byte
	for range maxPasscodeDraws {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, fmt.Errorf("rand passcode: %w", err)
		}
		if v := binary.BigEndian.Uint32(b[:]) & (1<<27 - 1); setup.IsValidPasscode(v) {
			return v, nil
		}
	}
	return 0, fmt.Errorf("bridge: random passcode: no valid one in %d draws", maxPasscodeDraws)
}

// RandomSalt returns 32 random bytes for the Spake2+ Verifier — the
// longest salt Matter §3.10.1.5 admits (16 to 32 bytes). Mirrors matter.js
// packages/protocol/src/protocol/DeviceCommissioner.ts:134 (the basic
// window's `randomBytes(32)`) and
// packages/node/src/behavior/system/commissioning/CommissioningClient.ts:524
// (the enhanced window's).
func RandomSalt() ([]byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("rand salt: %w", err)
	}
	return b, nil
}

// Commissioning window timeout constants.
//
//   - commissioningWindowMaxSec — standard upper bound for a commissioned
//     bridge per Matter §11.19.8.1 (chip CommissioningWindowManager.cpp:318-330
//     MaxCommissioningTimeout() at 6170af84: 15 × 60 s = 900 s).
//   - commissioningWindowMaxSecUncommissioned — extended upper bound for an
//     uncommissioned node (FabricCount == 0) per Matter §11.19.8.1 and chip
//     CommissioningWindowManager.cpp::MaxCommissioningTimeout() which returns
//     172 800 s (48 h) when the fabric table is empty and
//     CHIP_DEVICE_CONFIG_EXT_ADVERTISING is set.
const (
	commissioningWindowMaxSec               = uint16(900)
	commissioningWindowMaxSecUncommissioned = uint32(172800) // 48 h per Matter §11.19.8.1
)

// Errors surfaced by the commissioning-window APIs.
var (
	// ErrCommissioningWindowAlreadyOpen surfaces when a second
	// OpenCommissioningWindow lands while a window is already live.
	// The REST handler maps it to 409 Conflict.
	ErrCommissioningWindowAlreadyOpen = errors.New("bridge: commissioning window already open")
	// ErrCommissioningWindowNotConfigured surfaces when the bridge
	// has no passcode configured. The REST handler maps it to 503.
	ErrCommissioningWindowNotConfigured = errors.New("bridge: commissioning not configured (no passcode)")
	// ErrCommissioningWindowDurationInvalid surfaces when the
	// requested duration is outside the §11.19.8.1 valid range.
	// For commissioned bridges the range is [180, 900] s; for
	// uncommissioned devices (FabricCount == 0) the range is
	// [180, 172800] s (48 h).
	// It is a spec.Errorf the IM dispatcher maps by type to
	// InvalidCommand (0x85) per matter.js
	// AdministratorCommissioningServer.ts:#assertCommissioningWindowRequirements
	// (lines 199-209) which throws Status.InvalidCommand for out-of-range
	// timeout values.
	ErrCommissioningWindowDurationInvalid error = spec.Errorf(contract.StatusInvalidCommand, "bridge: commissioning window duration out of range")
)

// EndCommissioning closes the window after a successful
// CommissioningComplete: the commissioner it was opened for is done, so the
// window must not admit another one until an administrator opens a new
// one. Unlike [CommissioningWindow.RevokeWindow] it neither evicts PASE
// sessions nor touches the fail-safe — CommissioningComplete has already
// disarmed it, and the bridge clears the PASE sessions once the command's
// response is out (pase_close.go). No-op when no window is open. Mirrors matter.js
// DeviceCommissioner.endCommissioning, which failsafeContext.commissioned
// triggers (DeviceCommissioner.ts:160). Without it a second
// OpenCommissioningWindow right after a commissioning answered BUSY
// (TC-CADMIN-1.3 step 9, TC-ACL-2.8).
func (w *CommissioningWindow) EndCommissioning() {
	w.CloseFor(WindowClosedCommissioned)
}

// CloseFor closes the open window as [CommissioningWindow.EndCommissioning]
// does — neither PASE sessions nor the fail-safe are touched — and records
// reason as why it closed ([WindowState].CloseReason). No-op when no window
// is open.
func (w *CommissioningWindow) CloseFor(reason WindowCloseReason) {
	w.closeIf(reason, func() bool { return true })
}

// closeOnly is [CommissioningWindow.CloseFor] for the window generation
// names: no-op once that window closed, whoever's is open now.
func (w *CommissioningWindow) closeOnly(reason WindowCloseReason, generation uint64) {
	w.closeIf(reason, func() bool { return w.generation == generation })
}

// closeIf is CloseFor closing the window open now only if closes, asked
// under w.mu, says so.
func (w *CommissioningWindow) closeIf(reason WindowCloseReason, closes func() bool) {
	w.mu.Lock()
	if !w.open || !closes() {
		w.mu.Unlock()
		return
	}
	hook, restore := w.closeLocked(reason)
	w.mu.Unlock()
	runClose(hook, restore)
}

// FabricRemoved clears AdminFabricIndex when the fabric that opened the
// window is removed while it is open, and reports the change. Mirrors
// matter.js AdministratorCommissioningServer #fabricRemovedCallback, wired
// to the admin fabric's deleting event when the window opens; the window
// itself and AdminVendorId stay (TC-CADMIN-1.25 step 29).
func (w *CommissioningWindow) FabricRemoved(fabricIndex datatype.FabricIndex) {
	w.mu.Lock()
	if !w.open || !w.adminFabricSet || w.adminFabric != fabricIndex {
		w.mu.Unlock()
		return
	}
	w.adminFabricSet = false
	hook := w.transitionHooks()
	w.mu.Unlock()
	if hook != nil {
		hook()
	}
}

// transitionHooks returns what a transition fires — the bridge's
// attribute reporting, then the [CommissioningWindow.OnTransition]
// callbacks in registration order (the node facade's first) — as one
// func the caller runs once it released w.mu. Caller holds w.mu.
//
// The transition counts as running from here until that func returned
// ([CommissioningWindow.awaitSettled]); a caller that drops the func
// instead gives the transition back with endTransitionLocked or
// endTransition.
func (w *CommissioningWindow) transitionHooks() func() {
	own := w.onStateChanged
	state := w.snapshotLocked()
	if w.running == 0 {
		w.settled = make(chan struct{})
	}
	w.running++
	w.transitionGen++
	return func() {
		defer w.endTransition()
		if own != nil {
			own()
		}
		w.transitions.Emit(w.log.Load(), "matter.window.observer.panic", "window_transition", state)
	}
}

// endTransition gives back a transition taken by transitionHooks.
func (w *CommissioningWindow) endTransition() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.endTransitionLocked()
}

// endTransitionLocked is endTransition with w.mu held.
func (w *CommissioningWindow) endTransitionLocked() {
	if w.running == 0 {
		return
	}
	w.running--
	if w.running == 0 {
		close(w.settled)
	}
}

// claimSettleWait reports whether the caller may wait for the transition
// running now ([CommissioningWindow.awaitSettled]): a transition is
// running, and no caller was let wait for it, or a later one, before.
// One waiter per transition — the others, and every caller after a wait
// that ran out its bound, are judged at once
// ([Bridge.awaitPaseAcceptorOfOpening]).
func (w *CommissioningWindow) claimSettleWait() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running == 0 || w.settleWaitGen >= w.transitionGen {
		return false
	}
	w.settleWaitGen = w.transitionGen
	return true
}

// awaitSettled waits until no transition of the window is running — the
// window's state and what its hooks attach to it (the node's PASE
// acceptor, attached in the facade's hook) agree — or until done is
// closed or bound fires. It reports whether the window settled.
//
// The state changes under w.mu and the hooks run after it is released, so
// between the two the window reads as open while no PASE acceptor is
// attached yet, or as closed while the last one still is. matter.js sets
// the PASE commissioner and opens the window in one task, which no message
// interleaves (packages/protocol/src/protocol/DeviceCommissioner.ts:249-250
// at db91886c: setPaseCommissioner, then #openWindow, under the window
// mutex). A PBKDFParamRequest that would meet the gap waits for it
// ([Bridge.awaitPaseAcceptorOfOpening]).
func (w *CommissioningWindow) awaitSettled(done <-chan struct{}, bound <-chan time.Time) bool {
	w.mu.RLock()
	running, settled := w.running > 0, w.settled
	w.mu.RUnlock()
	if !running {
		return true
	}
	select {
	case <-settled:
		return true
	case <-done:
		return false
	case <-bound:
		return false
	}
}

// setLogger sets the logger a transition callback's panic is logged to.
func (w *CommissioningWindow) setLogger(l *slog.Logger) { w.log.Store(l) }

// setStateChanged installs the bridge's transition hook.
func (w *CommissioningWindow) setStateChanged(fn func()) {
	w.mu.Lock()
	w.onStateChanged = fn
	w.mu.Unlock()
}
