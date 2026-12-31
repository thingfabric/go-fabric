// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/clockvar"
	"thingfabric.dev/go-fabric/internal/observe"
)

// FailSafeChecker is the pre-open guard CommissioningWindow consults
// before opening a new commissioning window; a window requires one
// ([NewCommissioningWindow]). While a fail-safe is armed, or the rollback of one that
// ended still runs, a window is refused as Busy (Matter §11.19.8.1). The bridge wires this to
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
// over CASE stays. The fail-safe's control (core.FailSafeControl), which
// only the party that built the GeneralCommissioning server holds,
// implements it. Implementations must be goroutine-safe.
type FailSafeExpirer interface {
	ExpireFailSafeArmedOverPASE(ctx context.Context)
	// ExpireFailSafeOfPASESession is ExpireFailSafeArmedOverPASE for the
	// fail-safe the PASE session id armed; one another session armed stays,
	// also when id has extended it since.
	ExpireFailSafeOfPASESession(ctx context.Context, id datatype.SessionID)
	// ExpireFailSafeOnPASEClosed ends a fail-safe armed over a PASE
	// session the peer closed with CloseSession, with the rollback its
	// timeout runs (matter.js
	// packages/protocol/src/common/FailsafeContext.ts:77-86 at 2fc8945be); the
	// bridge calls it after it closed that session.
	ExpireFailSafeOnPASEClosed(ctx context.Context)
}

// PaseAcceptor takes the PASE pairings of one commissioning window.
// [PerExchangePaseProvider] is the module's.
type PaseAcceptor interface {
	// Resolve is the window's [PaseHandlerProvider].
	Resolve(key HandshakeKey) PaseHandler
	// Opened names the window the acceptor serves ([WindowState].Generation).
	// It is called once, before the first Resolve and under the window's
	// lock: it stores the value and returns, and calls nothing of the window.
	// A panic refuses the open, and whatever window is open stays.
	Opened(generation uint64)
	// Close ends the pairings in progress and takes no further one. It is
	// called once, without the window's lock, when the window closed or was
	// replaced; a Resolve that overlaps it or comes later returns nil. An
	// acceptor that no window took — another open was first — was never told a
	// window and is not closed. A panic is logged, and the window's end goes on.
	Close()
}

// PaseAcceptorSource makes the PASE acceptor of every window that opens
// ([CommissioningWindow.SetPaseAcceptorSource]).
type PaseAcceptorSource interface {
	// PaseAcceptor makes the acceptor of a window about to open. An error —
	// a malformed verifier — refuses the open, and whatever window is open
	// stays. It is asked without the window's lock, before the open is
	// decided, so an acceptor may be made that no window takes: it holds
	// nothing until Opened.
	PaseAcceptor(opening WindowOpening) (PaseAcceptor, error)
}

// WindowOpening is the window a [PaseAcceptorSource] makes an acceptor for.
type WindowOpening struct {
	// Own: the node opens it itself ([CommissioningWindow.OpenOwnWindow]).
	Own bool
	// Verifier is the one the administrator supplied, for the passcode it
	// chose; nil when the window pairs with the node's own passcode.
	Verifier *PaseVerifier
}

// PaseVerifier is the PASE verifier of an OpenCommissioningWindow with its
// PBKDF parameters.
type PaseVerifier struct {
	// Value is w0 and L, 97 bytes ([spake2.NewVerifierFromValue]).
	Value      []byte
	Iterations uint32
	Salt       []byte
}

// PaseSessionCloser closes the PASE sessions a host keeps outside the
// bridge's session registry, when the commissioning window they came from is
// revoked (Matter §11.19.8.3 step 1). A window attached to a bridge
// ([Bridge.AttachCommissioningWindow]) closes the sessions of the bridge's
// registry by itself, each with a CloseSession once it is idle: they are not
// this port's.
//
// The host records with each session the window it came from, which the
// window's acceptor was told ([PaseAcceptor.Opened]).
type PaseSessionCloser interface {
	// ClosePaseSessions closes the sessions of the window through names and of
	// every window before it, whatever window is open now, and returns the ids
	// of those it closed, also beside an error. The window ends the fail-safe
	// each of them armed; the host leaves the fail-safe alone.
	//
	// It is called once the window is closed — after the command's response
	// when a RevokeCommissioning came over PASE — outside the window's lock
	// and with a context that is not cancelled. The next window may open,
	// and be paired, while it runs.
	ClosePaseSessions(ctx context.Context, through uint64) ([]datatype.SessionID, error)
}

// CommissioningWindow is the node's one commissioning window: closed, or open
// by the node itself or by an administrator ([core.WindowController]).
//
// A window and the acceptor of its pairings are one state: a reader that sees
// the window open can pair with it, and once a close returned nobody can. The
// host makes the acceptor before the window opens
// ([CommissioningWindow.SetPaseAcceptorSource]). matter.js sets its PASE
// server and then its window under one mutex
// (packages/protocol/src/protocol/DeviceCommissioner.ts:246-251 at 2fc8945be).
//
// Every change of the state is told once, after it
// ([CommissioningWindow.OnTransition]).
type CommissioningWindow struct {
	// clock times the window (see [CommissioningWindow.SetClock]).
	clock clockvar.Var

	// mu guards every field below but transitions and log. Nothing of the
	// host runs under it but [PaseAcceptor.Opened].
	mu sync.RWMutex
	// state is the window as it stands, timer what closes it.
	state windowState
	timer clock.Timer
	// openedLast is the generation of the last window opened on purpose
	// ([CommissioningWindow.lastOpened]).
	openedLast uint64
	// blocked, while non-nil, refuses every window ([SetBlocked]); stopped:
	// the bridge stopped ([CommissioningWindow.stopTimer]), and no window
	// opens and no timer is armed from then on.
	blocked error
	stopped bool

	// The host's ports: see the setters and [CommissioningWindowConfig].
	acceptors         PaseAcceptorSource
	fabricCounter     func(context.Context) (int, error)
	failSafeChecker   FailSafeChecker
	failSafeExpirer   FailSafeExpirer
	paseSessionCloser PaseSessionCloser

	// What the bridge the window is attached to sets
	// ([Bridge.AttachCommissioningWindow]); nil on a window without one.
	//
	// setAcceptor makes the window's acceptor the bridge's, nil for none, and
	// returns what is left to do of the pairing it ended; standing reports
	// that the host attached one of its own there. Both run under mu.
	setAcceptor func(PaseHandlerProvider) (after func())
	standing    func() bool
	// onStateChanged reports the AdministratorCommissioning attributes to
	// subscribers, before the transition's callbacks.
	onStateChanged func()
	// administrator are the callbacks of a change of what CurrentWindow
	// answers ([CommissioningWindow.OnWindowChange]), run before both.
	administrator observe.Listeners[struct{}]
	// sessionOwner closes the bridge's PASE sessions at the start of a
	// revoke; lateSessions those of the window through names and the ones
	// before it once the window is closed, with the fail-safe each armed.
	sessionOwner func(ctx context.Context)
	lateSessions func(ctx context.Context, through uint64)

	// transitions are the callbacks every change of the window's state
	// runs ([CommissioningWindow.OnTransition]), in registration order.
	transitions observe.Listeners[WindowState]
	// log is the logger a transition callback's panic is logged to: the
	// bridge's, set when the window is attached; nil logs to
	// slog.Default.
	log atomic.Pointer[slog.Logger]
}

// SetClock sets the clock the window's timeout runs on; nil is
// [clock.System]. [Bridge.AttachCommissioningWindow] sets the bridge's.
// A window already open keeps the timer it was opened with.
func (w *CommissioningWindow) SetClock(c clock.Clock) { w.clock.Store(c) }

// CommissioningWindowConfig is a commissioning window's link to the
// node's fail-safe, fixed at construction: no setter replaces it, so no
// caller that reaches the window through the bridge detaches the guard of
// an open or the expiry of a revoke.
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

// SetPaseAcceptorSource wires the host's source of PASE acceptors: from then
// on every window that opens brings its acceptor, and none is attached while
// no window is open. Without a source (nil) the window attaches none, and the
// bridge's standing acceptor ([Bridge.AttachPaseHandlerProvider]) takes the
// pairings, whatever window is open. Set it before the first open.
//
// A bridge has one of the two: while a standing acceptor is attached the
// source is refused ([ErrStandingPaseAcceptor]) and changes nothing.
func (w *CommissioningWindow) SetPaseAcceptorSource(src PaseAcceptorSource) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if src != nil && w.standingLocked() {
		return ErrStandingPaseAcceptor
	}
	w.acceptors = src
	return nil
}

// A bridge's PASE acceptor is its window's or one the host attached standing,
// never both.
var (
	// ErrStandingPaseAcceptor refuses a window an acceptor of its own while
	// the host's standing one is attached
	// ([Bridge.AttachPaseHandlerProvider]).
	ErrStandingPaseAcceptor = errors.New("bridge: a standing PASE acceptor is attached")
	// ErrWindowPaseAcceptor refuses [Bridge.AttachPaseHandlerProvider] on a
	// bridge whose commissioning window brings its acceptor
	// ([CommissioningWindow.SetPaseAcceptorSource]).
	ErrWindowPaseAcceptor = errors.New("bridge: the commissioning window attaches the PASE acceptor")
)

// standingLocked reports that the bridge's acceptor is the host's standing
// one. Caller holds w.mu.
func (w *CommissioningWindow) standingLocked() bool { return w.standing != nil && w.standing() }

// ownsAcceptor reports that the window attaches the bridge's acceptor itself:
// it has a source, or is open on an acceptor it was given.
func (w *CommissioningWindow) ownsAcceptor() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.acceptors != nil || w.state.acceptor != nil
}

// attachStanding runs attach, which makes a standing acceptor the bridge's,
// unless the window attaches the acceptor itself ([ErrWindowPaseAcceptor]).
func (w *CommissioningWindow) attachStanding(attach func()) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.acceptors != nil || w.state.acceptor != nil {
		return ErrWindowPaseAcceptor
	}
	attach()
	return nil
}

// SetPaseSessionCloser wires (or clears, when nil) the hook that closes the
// PASE sessions a host keeps outside the bridge's registry when their window
// is revoked ([PaseSessionCloser]).
// Safe to call concurrently with [RevokeWindow].
func (w *CommissioningWindow) SetPaseSessionCloser(c PaseSessionCloser) {
	w.mu.Lock()
	w.paseSessionCloser = c
	w.mu.Unlock()
}

// setSessionOwner wires (or clears, when nil) the bridge's own close of
// its PASE sessions; see the sessionOwner and lateSessions fields.
func (w *CommissioningWindow) setSessionOwner(closePASE func(ctx context.Context), closeLate func(ctx context.Context, through uint64)) {
	w.mu.Lock()
	w.sessionOwner, w.lateSessions = closePASE, closeLate
	w.mu.Unlock()
}

// setAcceptorSlot wires (or clears, when nil) the bridge's acceptor; see the
// setAcceptor field.
func (w *CommissioningWindow) setAcceptorSlot(set func(PaseHandlerProvider) (after func()), standing func() bool) {
	w.mu.Lock()
	w.setAcceptor, w.standing = set, standing
	w.mu.Unlock()
}

// setStateChanged installs the bridge's transition hook.
func (w *CommissioningWindow) setStateChanged(fn func()) {
	w.mu.Lock()
	w.onStateChanged = fn
	w.mu.Unlock()
}

// OnWindowChange implements [core.WindowController]: fn runs after every
// change of what [CommissioningWindow.CurrentWindow] answers — not for the
// node's own window, which it does not show —, inline, without the window's
// lock and before anybody else hears of the transition.
func (w *CommissioningWindow) OnWindowChange(fn func()) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return w.administrator.Add(func(struct{}) { fn() })
}

// setLogger sets the logger a transition callback's panic is logged to.
func (w *CommissioningWindow) setLogger(l *slog.Logger) { w.log.Store(l) }

// OnTransition registers fn to run on every change of the window's state
// — open and close, whoever caused it — and returns the function that
// removes it. fn receives the state the transition left, taken where it
// changed: by the time fn runs, a later transition may have moved
// [CommissioningWindow.Snapshot].
//
// The callbacks run inline on the transition's goroutine (the opener's,
// the revoker's or the close timer's), without the window's lock, after
// the bridge's own reporting of the AdministratorCommissioning
// attributes, in registration order; a callback that panics is logged
// and the next one still runs (ADR 0025 principles 8 and 10). A second
// registration adds to the first, never replaces it: the node facade
// registers its own at construction, before a host can reach the window
// ([node.Node.Bridge]), so the facade's handling (the commissionable
// record) runs first and a host cannot remove it. A nil fn registers nothing;
// stop is idempotent. Safe to call concurrently.
func (w *CommissioningWindow) OnTransition(fn func(WindowState)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return w.transitions.Add(fn)
}

// SetFabricCounter wires (or clears, when nil) the fabric count
// [CommissioningWindow.OpenOwnWindow] derives its default timeout from.
// Without it the node counts as uncommissioned. The window asks it once
// per OpenOwnWindow; the node wires the same counter into
// [Bridge.SetFabricCounter], which asks it for every chunk wait claim
// under load, so fn must be cheap — the node's keeps the count until a
// fabric is installed or removed.
func (w *CommissioningWindow) SetFabricCounter(fn func(context.Context) (int, error)) {
	w.mu.Lock()
	w.fabricCounter = fn
	w.mu.Unlock()
}

// How long [CommissioningWindow.OpenOwnWindow] opens for without a timeout,
// before and after the node's first fabric (Matter §5.4.2.3). matter.js:
// packages/protocol/src/protocol/DeviceCommissioner.ts:344-349 at 2fc8945be
// (#ownWindowTimeout: MAXIMUM_COMMISSIONING_TIMEOUT,
// STANDARD_COMMISSIONING_TIMEOUT).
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
// unless the bridge has stopped: [ErrStopped] comes first. An
// AdministratorCommissioning command refused this way answers FAILURE:
// none of the cluster's own statuses means "refused by policy" (matter.js
// AdministratorCommissioningServer.ts: Busy only for a window already
// open, :222; PakeParameterError and InvalidCommand for the request,
// :83-89, :232-237).
var ErrCommissioningBlocked = errors.New("bridge: commissioning is blocked by the host")

// SetBlocked refuses every commissioning window while err is non-nil:
// [CommissioningWindow.OpenOwnWindow] and [CommissioningWindow.OpenWindow]
// return an error wrapping [ErrCommissioningBlocked] and err — after
// [Bridge.Stop], [ErrStopped] first — so the node's own window, a basic
// window and both AdministratorCommissioning commands stay closed and no
// commissionable record is advertised; a commissioning under way when the block
// is set ends as RevokeCommissioning ends it — the PASE sessions close, the
// fail-safe armed over PASE expires and an open window is revoked — whether or
// not a window is still open: the window's timer ends the window, not the
// commissioner's session or its fail-safe. nil lifts the block; nothing reopens
// by itself here (the node facade reopens an uncommissioned node's own window).
// Paired controllers are unaffected: the block concerns new commissioning only.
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

// OpenOwnWindow opens the node's own commissioning window — the window an
// uncommissioned node opens at start, or one the application opens — for
// timeout, or, when timeout is 0, for 48 h while the node has no fabric and
// 15 min once it has one. Invoked again while the node's own window is open,
// it restarts it: another window takes its place, with an acceptor of its
// own, and no close is told. It is closed by its timer, by
// CommissioningComplete ([CommissioningWindow.EndCommissioning]) and by
// RevokeCommissioning; an administrator's OpenCommissioningWindow replaces it
// instead of answering Busy. The AdministratorCommissioning attributes keep
// reading WindowNotOpen, which matter.js keeps for administrator windows
// only.
//
// The window owns no advertisement: a host announces CM=1 while
// [CommissioningWindow.IsOwnWindow] holds, in its transition callback
// ([CommissioningWindow.OnTransition]).
//
// Mirrors matter.js packages/protocol/src/protocol/DeviceCommissioner.ts
// (allowBasicCommissioning without byAdministrator, #ownWindowTimeout) and
// packages/node/src/behavior/system/commissioning/CommissioningServer.ts
// enterCommissionableMode.
func (w *CommissioningWindow) OpenOwnWindow(ctx context.Context, timeout time.Duration) error {
	return w.openOwnWindow(ctx, timeout, nil, false)
}

// OpenOwnWindowWith is [CommissioningWindow.OpenOwnWindow] with acceptor in
// place of the source's: a window of the node with credentials of its own. An
// open that is refused leaves acceptor as it was, neither told nor closed.
func (w *CommissioningWindow) OpenOwnWindowWith(ctx context.Context, timeout time.Duration, acceptor PaseAcceptor) error {
	return w.openOwnWindow(ctx, timeout, acceptor, false)
}

// openOwnWindow is [CommissioningWindow.OpenOwnWindowWith], acceptor nil for
// the source's. keepLockout: the node brings its window back after the attempt
// cap closed another one, which leaves the lockout of those attempts in force.
func (w *CommissioningWindow) openOwnWindow(ctx context.Context, timeout time.Duration, acceptor PaseAcceptor, keepLockout bool) error {
	if err := w.openRefused(windowOwn); err != nil {
		return err
	}
	if timeout <= 0 {
		timeout = w.ownWindowTimeout(ctx)
	}
	if acceptor == nil {
		var err error
		if acceptor, err = w.makeAcceptor(WindowOpening{Own: true}); err != nil {
			return err
		}
	}
	return w.open(windowState{kind: windowOwn, timeout: timeout, acceptor: acceptor}, keepLockout)
}

// reopenAfterLockout opens the node's own window again that failed attempts
// closed, generation closed, for the time that one was opened for. It opens
// nothing when another window opened since or the host closed or revoked the
// window meanwhile; whether it did is asked where the window opens, so a
// host's call beside it wins. The lockout stays the last one of its streak:
// the attempts in this window engage the next, longer one.
func (w *CommissioningWindow) reopenAfterLockout(closed uint64) error {
	due := func() time.Duration {
		if w.state.open() || w.state.generation != closed {
			return 0
		}
		return w.state.reopenFor
	}
	w.mu.RLock()
	timeout := due()
	w.mu.RUnlock()
	if timeout == 0 {
		return nil
	}
	acceptor, err := w.makeAcceptor(WindowOpening{Own: true})
	if err != nil {
		return err
	}
	w.mu.Lock()
	if due() == 0 {
		w.mu.Unlock()
		return nil
	}
	rest, err := w.openLocked(windowState{kind: windowOwn, timeout: timeout, acceptor: acceptor}, true)
	w.mu.Unlock()
	if err != nil {
		return err
	}
	rest()
	return nil
}

// ownWindowTimeout is how long the node's own window stays open by default.
func (w *CommissioningWindow) ownWindowTimeout(ctx context.Context) time.Duration {
	w.mu.RLock()
	counter := w.fabricCounter
	w.mu.RUnlock()
	if counter != nil {
		if n, err := counter(ctx); err == nil && n > 0 {
			return OwnWindowTimeoutCommissioned
		}
	}
	return OwnWindowTimeoutUncommissioned
}

// OpenWindow implements [core.WindowController]: an administrator's window,
// enhanced with the verifier params carries, or basic with the node's own
// passcode. The node's own window gives way to it; beside another
// administrator's, or under an armed fail-safe, it is Busy (Matter
// §11.19.8.1).
//
// The acceptor is made before anything changes: one the source refuses
// leaves the window that is open as it is, as matter.js builds the PASE server
// of a verifier before it asks for the window
// (packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:99-106
// at 2fc8945be).
//
// Opening a window arms no fail-safe: the commissioner's ArmFailSafe or
// the 60 s arm of its PASE session
// (core.FailSafeControl.ArmOnPaseSession) does, as in matter.js.
func (w *CommissioningWindow) OpenWindow(_ context.Context, params core.OpenWindowParams) error {
	next := windowState{
		kind:          windowAdminEnhanced,
		timeout:       time.Duration(params.CommissioningTimeoutSeconds) * time.Second,
		discriminator: params.Discriminator,
		adminFabric:   params.AdminFabricIndex,
		adminVendor:   params.AdminVendorID,
	}
	switch params.Kind {
	case core.WindowKindEnhanced: // next is one already
	case core.WindowKindBasic:
		next.kind = windowAdminBasic
	case core.WindowKindJointFabric:
		next.kind = windowJointFabric
	}
	if err := w.openRefused(next.kind); err != nil {
		return err
	}
	// Asked without the window's lock. A window without a checker (the zero
	// value) opens for no administrator.
	w.mu.RLock()
	checker := w.failSafeChecker
	w.mu.RUnlock()
	if checker == nil || checker.FailSafeArmed() {
		return core.ErrAdmCommBusy
	}
	if longest := adminWindowTimeoutMax(params.IsUncommissioned); next.timeout < adminWindowShortest || next.timeout > longest {
		return ErrCommissioningWindowDurationInvalid
	}
	var opening WindowOpening
	if next.kind.supplied() {
		opening.Verifier = &PaseVerifier{Value: params.PAKEPasscodeVerifier, Iterations: params.Iterations, Salt: params.Salt}
	}
	acceptor, err := w.makeAcceptor(opening)
	if err != nil {
		return err
	}
	next.acceptor = acceptor
	return w.open(next, false)
}

// makeAcceptor asks the host's source for the acceptor of a window; nil
// without a source.
func (w *CommissioningWindow) makeAcceptor(opening WindowOpening) (PaseAcceptor, error) {
	w.mu.RLock()
	src := w.acceptors
	w.mu.RUnlock()
	if src == nil {
		return nil, nil
	}
	acceptor, err := src.PaseAcceptor(opening)
	if err != nil {
		return nil, fmt.Errorf("the window's PASE acceptor: %w", err)
	}
	if acceptor == nil {
		return nil, errNoPaseAcceptor
	}
	return acceptor, nil
}

// errNoPaseAcceptor refuses a window whose source made no acceptor.
var errNoPaseAcceptor = errors.New("bridge: the PaseAcceptorSource made no acceptor")

// openRefused is why a window of kind cannot open now, nil when it can; the
// open asks again where it opens ([CommissioningWindow.open]).
func (w *CommissioningWindow) openRefused(kind windowKind) error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.openRefusedLocked(kind)
}

// openRefusedLocked is [CommissioningWindow.openRefused]: the bridge stopped
// ([ErrStopped]), before commissioning is blocked ([ErrCommissioningBlocked]),
// before an administrator's window is open. Caller holds w.mu.
func (w *CommissioningWindow) openRefusedLocked(kind windowKind) error {
	switch {
	case w.stopped:
		return ErrStopped
	case w.blocked != nil:
		return fmt.Errorf("%w: %w", ErrCommissioningBlocked, w.blocked)
	case w.state.byAdministrator() && kind == windowOwn:
		return ErrAdministratorWindowOpen
	case w.state.byAdministrator():
		return core.ErrAdmCommBusy
	}
	return nil
}

// open makes next the window, with its acceptor, unless it is refused by now
// — a block, a stop or another administrator's open since the caller asked.
// A window of the node goes: an administrator's closes it first, the node's
// own takes its place without a close.
func (w *CommissioningWindow) open(next windowState, keepLockout bool) error {
	w.mu.Lock()
	rest, err := w.openLocked(next, keepLockout)
	w.mu.Unlock()
	if err != nil {
		return err
	}
	rest()
	return nil
}

// openLocked is [CommissioningWindow.open] under the window's lock; rest is
// what is left to do without it. Caller holds w.mu.
func (w *CommissioningWindow) openLocked(next windowState, keepLockout bool) (rest func(), err error) {
	if err := w.openRefusedLocked(next.kind); err != nil {
		return nil, err
	}
	next.generation = w.state.generation + 1
	next.openedAt = w.clock.Load().Now()
	// The acceptor is told before anything changed, so one that fails here
	// leaves the window as it is.
	if err := w.tellAcceptorLocked(next); err != nil {
		return nil, err
	}
	closed := func() {}
	if w.state.open() && !next.own() {
		closed = w.closeLocked(WindowClosedReplaced)
	}
	before := w.state.administrator()
	replaced := w.replaceLocked(next)
	if !keepLockout {
		w.openedLast = next.generation
	}
	w.timer = w.clock.Load().AfterFunc(next.timeout, func() { w.closeOnly(WindowClosedTimeout, next.generation) })
	told := w.transitionLocked(before)
	return func() {
		// Deferred, so a callback that panics leaves none of the others out.
		defer told()
		defer replaced()
		closed()
	}, nil
}

// tellAcceptorLocked tells the acceptor of next, if it has one, its window. It
// is an error when the acceptor panics, and when the bridge's acceptor is the
// host's standing one. Caller holds w.mu.
func (w *CommissioningWindow) tellAcceptorLocked(next windowState) error {
	if next.acceptor == nil {
		return nil
	}
	if w.standingLocked() {
		return ErrStandingPaseAcceptor
	}
	told := false
	observe.Contain(w.log.Load(), "matter.window.acceptor.panic", "opened", func() {
		next.acceptor.Opened(next.generation)
		told = true
	})
	if !told {
		return errAcceptorPanicked
	}
	return nil
}

// errAcceptorPanicked refuses a window whose acceptor panicked when it was
// told its window.
var errAcceptorPanicked = errors.New("bridge: the window's PASE acceptor panicked in Opened")

// replaceLocked makes next the window's state and its acceptor the bridge's,
// in one step for every reader, and stops the timer of the state before. It
// returns what is left to do of the acceptor before, without the lock. Caller
// holds w.mu.
func (w *CommissioningWindow) replaceLocked(next windowState) (after func()) {
	before := w.state.acceptor
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	w.state = next
	var attach PaseHandlerProvider
	if next.acceptor != nil {
		attach = next.acceptor.Resolve
	}
	ended := func() {}
	if (before != nil || next.acceptor != nil) && w.setAcceptor != nil {
		ended = w.setAcceptor(attach)
	}
	return func() {
		if before != nil {
			defer observe.Contain(w.log.Load(), "matter.window.acceptor.panic", "close", before.Close)
		}
		ended()
	}
}

// closeLocked closes the window for reason and returns the rest of the close,
// for the caller to run without the lock: the pairing in progress ends, then
// the transition is told. Caller holds w.mu.
func (w *CommissioningWindow) closeLocked(reason WindowCloseReason) (rest func()) {
	before := w.state.administrator()
	next := windowState{generation: w.state.generation, closeReason: reason}
	if reason == WindowClosedFailedAttempts && w.state.own() {
		next.reopenFor = w.state.timeout
	}
	after := w.replaceLocked(next)
	told := w.transitionLocked(before)
	return func() {
		defer told()
		after()
	}
}

// transitionLocked returns what tells the state as it is now, before being the
// administrator's window there was — the cluster's DataVersion, the bridge's
// attribute reporting, then the [CommissioningWindow.OnTransition] callbacks
// in registration order (the node facade's first) — for the caller to run once
// it released w.mu. Caller holds w.mu.
func (w *CommissioningWindow) transitionLocked(before core.WindowStatusSnapshot) func() {
	changed, state := w.onStateChanged, w.state.public()
	return func() {
		if state.Administrator != before {
			w.administrator.Emit(w.log.Load(), "matter.window.observer.panic", "window_change", struct{}{})
		}
		if changed != nil {
			changed()
		}
		w.transitions.Emit(w.log.Load(), "matter.window.observer.panic", "window_transition", state)
	}
}

// lastOpened is the generation of the window opened last, the ones the
// node brought back by itself after the attempt cap left out; 0 for none.
func (w *CommissioningWindow) lastOpened() uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.openedLast
}

// stopTimer closes the window for the bridge's stop without telling anybody,
// so no timer stays armed on the bridge's clock after Stop (ADR 0026 P5) and
// no reader sees an open window on a stopped bridge. The bridge is
// single-run: from then on OpenOwnWindow and OpenWindow return [ErrStopped]
// and arm nothing.
func (w *CommissioningWindow) stopTimer() {
	w.mu.Lock()
	w.stopped = true
	after := func() {}
	if w.state.open() {
		after = w.replaceLocked(windowState{generation: w.state.generation, closeReason: WindowClosedShutdown})
	}
	w.mu.Unlock()
	after()
}

// The window is the AdministratorCommissioning server's controller and
// reports a window the node opened itself: a signature drift of either
// interface would drop the capability without a compile error.
var (
	_ core.WindowController  = (*CommissioningWindow)(nil)
	_ core.AnyWindowReporter = (*CommissioningWindow)(nil)
	_ PaseAcceptor           = (*PerExchangePaseProvider)(nil)
)

// RevokeWindow implements [core.WindowController]. Per Matter §11.19.8.3
// step 1 the open PASE sessions of the bridge the window is attached to end
// first, whether or not a commissioning window is open. Then the window is
// closed (if open), the transition is told, and what a pairing completed
// meanwhile left behind goes, with the PASE sessions a host keeps itself
// ([PaseSessionCloser]).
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

// endSessionsOf closes the PASE sessions of the window through names and of
// every window before it, none of which is open any more, the bridge's and
// then the host's, and ends the fail-safe each of them armed. In a
// RevokeCommissioning over PASE the host's close waits for the command's
// response: the session that carries it may be one of them.
func (w *CommissioningWindow) endSessionsOf(ctx context.Context, through uint64) {
	w.mu.RLock()
	late, closer := w.lateSessions, w.paseSessionCloser
	w.mu.RUnlock()
	if late != nil {
		late(ctx, through)
	}
	if closer == nil {
		return
	}
	closeHosts := func() {
		run := context.WithoutCancel(ctx)
		ids, err := closer.ClosePaseSessions(run, through)
		if l := w.log.Load(); err != nil && l != nil {
			l.WarnContext(run, "matter.session.pase_close_host", slog.Any("err", err))
		}
		for _, id := range ids {
			w.expireFailSafeOf(run, id)
		}
	}
	if !contract.SubjectOf(ctx).IsPASE() || !im.DeferAfterResponse(ctx, closeHosts) {
		closeHosts()
	}
}

// revokeWindow is [CommissioningWindow.RevokeWindow] closing for reason.
func (w *CommissioningWindow) revokeWindow(ctx context.Context, reason WindowCloseReason) error {
	// Matter §11.19.8.3 step 1: close any open PASE session before
	// touching window state. Mirrors matter.js
	// packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:144-147
	// at 2fc8945be (revokeCommissioning, step 1: getPaseSession() →
	// paseSession.initiateClose()).
	//
	// The bridge the window is attached to closes each PASE session of
	// its registry once it is idle, by id, as matter.js's
	// paseSession.initiateClose defers the close until the session's
	// exchanges end (NodeSession deferredClose) — revoked over the PASE
	// session itself, after the command's response is acknowledged
	// (closing first left the RevokeCommissioning unanswered, TC-CADMIN-1.10
	// step 9) — each with a CloseSession first; see
	// [Bridge.closePASESessionsOnRevoke].
	w.mu.RLock()
	owner := w.sessionOwner
	w.mu.RUnlock()
	if owner != nil {
		owner(ctx)
	}

	// Matter §11.19.8.3 step 1 also expires the fail-safe the PASE
	// session holds, before the window-state check, with the rollback its
	// timeout runs — an aborted commissioning's fabric does not survive
	// the revoke (TC-CGEN-2.4) and the next OpenCommissioningWindow is not
	// Busy. A fail-safe an administrator armed over CASE is left alone
	// (core.FailSafeControl.ExpireFailSafeArmedOverPASE names where
	// matter.js and connectedhomeip differ).
	w.expirePASEFailSafe(ctx)

	// A pairing that completed since step 1 left a session: it goes once
	// the window is closed and no further one can complete, with the
	// fail-safe it armed. The host's own PASE sessions go then too.
	w.mu.Lock()
	defer w.endSessionsOf(ctx, w.state.generation)
	if !w.state.open() {
		w.state.reopenFor = 0
		w.mu.Unlock()
		// The wire-layer WindowNotOpenError check (Matter §11.19.8.3 Step 2)
		// is cluster/core/administrator_commissioning.go's, so a revoke
		// without a window still ends the PASE sessions above.
		return nil
	}
	rest := w.closeLocked(reason)
	w.mu.Unlock()
	rest()
	return nil
}

// EndCommissioning closes the window after a successful
// CommissioningComplete: the commissioner it was opened for is done, so the
// window must not admit another one until an administrator opens a new
// one. Unlike [CommissioningWindow.RevokeWindow] it neither evicts PASE
// sessions nor touches the fail-safe — CommissioningComplete has already
// disarmed it, and the bridge clears the PASE sessions once the command's
// response is out (pase_close.go). No-op when no window is open. Mirrors matter.js
// DeviceCommissioner.endCommissioning, which failsafeContext.commissioned
// triggers (DeviceCommissioner.ts:164). Without it a second
// OpenCommissioningWindow right after a commissioning answered BUSY
// (TC-CADMIN-1.3 step 9, TC-ACL-2.8).
func (w *CommissioningWindow) EndCommissioning() {
	w.CloseFor(WindowClosedCommissioned)
}

// CloseFor closes the open window as [CommissioningWindow.EndCommissioning]
// does — neither PASE sessions nor the fail-safe are touched — and records
// reason as why it closed ([WindowState].CloseReason). With no window open it
// changes nothing but this: a window of the node that failed attempts closed
// does not come back by itself any more.
func (w *CommissioningWindow) CloseFor(reason WindowCloseReason) {
	w.mu.Lock()
	w.state.reopenFor = 0 // an open window has none
	w.mu.Unlock()
	w.closeIf(reason, func(windowState) bool { return true })
}

// closeOnly is [CommissioningWindow.CloseFor] for the window generation
// names: no-op once that window closed, whoever's is open now.
func (w *CommissioningWindow) closeOnly(reason WindowCloseReason, generation uint64) {
	w.closeIf(reason, func(st windowState) bool { return st.generation == generation })
}

// closeIf is CloseFor closing the window open now only if closes, asked
// under w.mu, says so of it.
func (w *CommissioningWindow) closeIf(reason WindowCloseReason, closes func(windowState) bool) {
	w.mu.Lock()
	if !w.state.open() || !closes(w.state) {
		w.mu.Unlock()
		return
	}
	rest := w.closeLocked(reason)
	w.mu.Unlock()
	rest()
}

// FabricRemoved clears AdminFabricIndex when the fabric that opened the
// window is removed while it is open, and reports the change. Mirrors
// matter.js AdministratorCommissioningServer #fabricRemoved
// (packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:265-270
// at 2fc8945be); the window itself and AdminVendorId stay (TC-CADMIN-1.25
// step 29).
func (w *CommissioningWindow) FabricRemoved(fabricIndex datatype.FabricIndex) {
	w.mu.Lock()
	if fabricIndex == 0 || !w.state.open() || w.state.adminFabric != fabricIndex {
		w.mu.Unlock()
		return
	}
	before := w.state.administrator()
	w.state.adminFabric = 0
	told := w.transitionLocked(before)
	w.mu.Unlock()
	told()
}

// The time an administrator may ask for (Matter §11.19.8.1).
const (
	adminWindowShortest = 180 * time.Second
	// adminWindowTimeoutMaxCommissioned bounds it on a node with a fabric.
	adminWindowTimeoutMaxCommissioned = 900 * time.Second
	// adminWindowTimeoutMaxUncommissioned bounds it on one without.
	adminWindowTimeoutMaxUncommissioned = 48 * time.Hour
)

// adminWindowTimeoutMax is the longest time an administrator's window may
// have. It follows connectedhomeip
// (src/app/server/CommissioningWindowManager.cpp:361-373 at 043d5633: 48 h
// while the fabric table is empty and extended advertising is built in, else
// 15 min;
// src/app/clusters/administrator-commissioning-server/AdministratorCommissioningLogic.cpp:65,
// :95 apply it). matter.js caps the command at maximumCommissioningTimeout
// (packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:229-239
// at 2fc8945be), 15 minutes by default (:286); its 48 h belong to the window
// the node opens itself
// (packages/protocol/src/protocol/DeviceCommissioner.ts:344-349).
func adminWindowTimeoutMax(uncommissioned bool) time.Duration {
	if uncommissioned {
		return adminWindowTimeoutMaxUncommissioned
	}
	return adminWindowTimeoutMaxCommissioned
}

// ErrCommissioningWindowDurationInvalid refuses a window whose time is outside
// the range of Matter §11.19.8.1: 180 s to 900 s, or to 48 h on a node without
// a fabric. The Interaction Model answers it InvalidCommand, as matter.js does
// (packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:229-239
// at 2fc8945be).
var ErrCommissioningWindowDurationInvalid error = spec.Errorf(contract.StatusInvalidCommand, "bridge: commissioning window duration out of range")
