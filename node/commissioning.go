// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/bridgeseam"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/store"
)

// Multi-admin: the AdministratorCommissioning cluster (0x003C), which
// RootNode mandates, and the commissioning window behind it.
//
// A controller that already owns a fabric shares the device with a second
// one by invoking OpenCommissioningWindow with a PAKE verifier computed from
// a passcode it chose (chip-tool `pairing open-commissioning-window`, the
// "share" button in every ecosystem app). For the window's lifetime the
// device must run PASE against THAT verifier rather than its own passcode,
// advertise itself as in an enhanced window (CM=2) under the discriminator
// the window carries, and fall back to its configured state when the window
// closes or is revoked. The cluster server owns the command surface; the
// [bridge.CommissioningWindow] owns the window; this file plugs the
// two into the node's PASE provider and advertisement, for every host
// that builds a node with this package. Mirrors matter.js
// AdministratorCommissioningServer.ts openCommissioningWindow →
// PaseServer.fromVerificationValue, and the advertisement of
// DeviceCommissioner.ts.

// commissioningHost is what the window needs from the node. Each field is
// set once during wiring.
type commissioningHost struct {
	br       *Bridge
	sessions *operational.Manager
	root     *RootClusters
	logger   *slog.Logger
	// passcode and iterations are the configured commissioning secret
	// ([commissioningHost.configuredCredentials]).
	passcode   uint32
	iterations int
	// responderParams is what the window's PASE adapters advertise
	// (security.go responderSessionParams).
	responderParams *sessionparams.Parameters
	advert          bridge.CommissioningAdvertisement
	// deviceType is the record's device type when advert carries none
	// ([ProductDescription].DeviceType zero).
	deviceType *commissionableDeviceType
	// basic is the last [Node.OpenBasicWindow] window that opened, nil for
	// none ([commissioningHost.basicOf]).
	basic atomic.Pointer[basicWindow]
	// observers lists the host's observers, Config.Observers first
	// (Node.observerList); nil: none.
	observers func() []Observers
	// runValues is the node's run values (Node.runValues), the context of
	// an observer of a window transition; nil: context.Background().
	runValues func() context.Context
	// life is the node's lifetime (Node.life), the context of a window
	// PASE session's auto-armed fail-safe.
	life context.Context
	// onDemand is [Commissioning].WindowOnDemand: the node opens its own
	// window only on the host's call, never by itself
	// (reopenIfDecommissioned and Start's open).
	onDemand bool
	// rotatingID advances the Rotating Device Identifier's lifetime
	// counter and returns the RI of the window being advertised
	// (rotatingDeviceID.next); nil when [Commissioning].RotatingDeviceID
	// is off, and the record carries no RI.
	rotatingID func(context.Context) string

	// recordMu guards the four fields below, by which one goroutine at a
	// time publishes the window's record ([commissioningHost.settleRecord]):
	// recordWanted counts the transitions, recordCancel ends the BLE step of
	// the pass running, and recorded is the window state the record was last
	// published for, read and written by the running pass alone.
	recordMu      sync.Mutex
	recordRunning bool
	recordWanted  uint64
	recordCancel  context.CancelFunc
	recorded      bridge.WindowState
	// recordAgain has the next pass publish whatever recorded says.
	recordAgain atomic.Bool
	// bleOwed: an own window is off BLE because the fabrics were not counted;
	// retryBLE has the node call [commissioningHost.settleBLE] until it is done.
	bleOwed  atomic.Bool
	retryBLE func()

	// ble is whether the node has a BLE radio (Network.GATT); clk paces
	// the bound of leaving it. fabricCount counts the node's fabrics
	// (set by wireCommissioningWindow): fabrics.count, the cached count
	// it shares with the bridge and the window.
	ble         bool
	clk         Clock
	fabricCount func(context.Context) (int, error)
	fabrics     *fabricCountCache

	// announcedMu guards announcedDiscriminator and announcedMode.
	announcedMu            sync.Mutex
	announcedMode          uint8  // CM of the published commissionable record; 0 none
	announcedDiscriminator uint16 // its discriminator

	// reopenMu guards reopenTimer, the pending reopen of the node's own
	// window after a lockout ([commissioningHost.reopenAfterLockout]); nil
	// before the first.
	reopenMu    sync.Mutex
	reopenTimer clock.Timer
	// unlessStopping runs fn unless a Stop began, and holds a Stop until fn
	// returned (Node.unlessStopping).
	unlessStopping func(fn func())

	// onWindow is the pairing recorder's view of every transition
	// (pairRecorder.window), with the state the transition left; nil:
	// none.
	onWindow func(*bridge.CommissioningWindow, bridge.WindowState)
}

// wireCommissioningWindow builds the window, gives it to the bridge and the
// cluster, and installs the hooks. Called once the session manager exists.
func wireCommissioningWindow(ctx context.Context, h *commissioningHost, st store.Fabrics) error {
	// The window's link to the fail-safe is its configuration; the window
	// and AdministratorCommissioning's controller are attached once.
	window, err := bridge.NewCommissioningWindow(bridge.CommissioningWindowConfig{
		FailSafeChecker: h.root.GeneralCommissioning,
		FailSafeExpirer: h.root.failSafe,
	})
	if err != nil {
		return fmt.Errorf("node: commissioning window: %w", err)
	}
	if err := h.br.AttachCommissioningWindow(window); err != nil {
		return fmt.Errorf("node: commissioning window: %w", err)
	}
	if err := h.root.AdministratorCommissioning.AttachWindowController(window); err != nil {
		return fmt.Errorf("node: commissioning window: %w", err)
	}
	h.fabrics = h.root.fabrics
	fabrics := h.fabrics.count
	window.SetFabricCounter(fabrics)
	h.br.SetFabricCounter(fabrics)
	h.fabricCount = fabrics

	// No PaseSessionCloser: the bridge closes the PASE sessions of the
	// registry by itself, each by id once it is idle.
	if err := window.SetPaseAcceptorSource(h); err != nil {
		return fmt.Errorf("node: commissioning window: %w", err)
	}
	// The facade's callback is the window's first: the window is not yet
	// reachable by a host ([Node.Bridge] hands it out after New), so every
	// host callback registers after it, runs after it and cannot remove it
	// — the stop is dropped. The pairing recorder records the state the
	// transition left, not one a later transition may have moved.
	window.OnTransition(func(state bridge.WindowState) {
		//nolint:contextcheck // the hook fires on a window transition, outside any request; the announce is bounded by the node's lifetime
		basicClosed := !state.Open && h.basicOf(state.Generation) != nil
		h.settleRecord(ctx, window)
		// The host's observer runs after the facade's handling, the pairing
		// recorder after it.
		h.notifyTransition(h.observerContext(), window) //nolint:contextcheck // the transition carries no request: the observers get the node's run values, not the window's lifetime
		if h.onWindow != nil {
			h.onWindow(window, state)
		}
		h.dropBasic(state)
		if !basicClosed && !state.Open && state.CloseReason == bridge.WindowClosedFailedAttempts && !h.onDemand {
			if end := bridgeseam.Of(h.br).PaseLockoutEnd(); !end.IsZero() {
				h.reopenAfterLockout(ctx, st, state.Generation, end.Sub(h.clk.Now()))
			}
		}
		if basicClosed && ctx.Err() == nil {
			// A basic window closed on a node without a fabric: the node's
			// own window with the configured credentials comes back, as at
			// start. After the observer saw the close, so the host sees
			// close, then open.
			h.reopenIfDecommissioned(ctx, st, state.CloseReason == bridge.WindowClosedFailedAttempts) //nolint:contextcheck // as above
		}
	})
	return nil
}

// settleRecord publishes the commissionable record of the window as it is
// now, on DNS-SD and BLE, or withdraws it while the window is closed.
//
// Transitions run on the goroutine that changed the window — an open and a
// revoke of two administrators' sessions, the window's timer, the host's
// call — so two can overlap, and one can be overtaken by a later one. It
// therefore does not act for the transition that called it: it reads the
// window as it is now, so whichever transition runs last leaves the record as
// the window is.
//
// One goroutine at a time publishes. A transition that meets one publishing
// leaves its state to it and returns: the publisher reads the window again
// once its pass is through. It does not wait, because a pass calls the host —
// its advertiser, its radio's service registration — and the host may close or
// open a window from inside that call.
//
// ctx is the window's lifetime (Node.windowLife), which Stop cancels first.
// Once it is done the record and the radio are Stop's — br.Stop withdraws
// every record and stops the BLE advertisement — so no announce, withdraw or
// BLE step runs under the cancelled lifetime.
func (h *commissioningHost) settleRecord(ctx context.Context, window *bridge.CommissioningWindow) {
	h.recordMu.Lock()
	defer h.recordMu.Unlock()
	h.recordWanted++
	if h.recordRunning {
		h.recordCancel()
		return
	}
	h.recordRunning = true
	defer func() { h.recordRunning = false }()
	for done := uint64(0); done != h.recordWanted; {
		done = h.recordWanted
		var bleCtx context.Context
		bleCtx, h.recordCancel = context.WithCancel(ctx)
		h.publishUnlocked(ctx, bleCtx, window)
		h.recordCancel()
	}
}

// publishUnlocked is one pass of settleRecord: it gives recordMu, held by
// the caller, back while it runs. bleCtx ends when a later transition
// supersedes the pass, so a slow registration with the radio does not hold
// that one's record back.
func (h *commissioningHost) publishUnlocked(ctx, bleCtx context.Context, window *bridge.CommissioningWindow) {
	h.recordMu.Unlock()
	defer h.recordMu.Lock()
	st := window.Snapshot()
	if again := h.recordAgain.Swap(false); st == h.recorded && !again {
		return
	}
	h.bleOwed.Store(false)
	h.recorded = st
	live := ctx.Err() == nil
	adv := h.advertisement()
	switch {
	case st.Own:
		// The node's own window, advertised CM=1 (matter.js
		// allowBasicCommissioning), a basic window under its own
		// discriminator.
		if b := h.basicOf(st.Generation); b != nil {
			adv.Discriminator = b.discriminator
		}
		if live {
			adv = h.withRotatingID(ctx, adv)
			h.announce(ctx, adv, "commissioning.own_window.announce")
			h.followOnBLE(bleCtx, adv)
		}
		h.logger.InfoContext(ctx, "commissioning.own_window.open", slog.Int("discriminator", int(adv.Discriminator)))
	case st.SuppliedVerifier:
		adv.Discriminator = st.Discriminator
		adv.CommissioningMode = 2 // §4.3.1.3 CM=2: enhanced window opened by an admin
		if st.JointFabric {
			// CM=3: a joint commissioning window (connectedhomeip
			// CommissioningWindowManager.cpp:534 at 043d5633, kEnabledJointFabric).
			adv.CommissioningMode = 3
		}
		if live {
			h.announce(ctx, h.withRotatingID(ctx, adv), "commissioning.window.announce")
			// An administrator's window is never on BLE: the node has a
			// fabric (matter.js BleAdvertiser announces basic windows only,
			// BleAdvertiser.ts:40-42, and only while uncommissioned,
			// ServerNetworkRuntime.ts:271-274).
			h.withdrawBLE(ctx)
		}
		h.logger.InfoContext(ctx, "commissioning.window.open", slog.Int("discriminator", int(adv.Discriminator)))
	case st.Administrator.Status == admdef.CommissioningWindowStatusBasicWindowOpen:
		// An administrator's basic window: the record under the configured
		// discriminator, CM=1, as matter.js #openWindow advertises it
		// (DeviceCommissioner.ts:269-301 at 2fc8945be).
		if live {
			h.announce(ctx, h.withRotatingID(ctx, adv), "commissioning.basic_window.announce")
			h.withdrawBLE(ctx)
		}
		h.logger.InfoContext(ctx, "commissioning.basic_window.open", slog.Int("discriminator", int(adv.Discriminator)))
	case !st.Open:
		// No window: no commissionable record (matter.js #closeWindow:
		// exitCommissioningMode).
		if live {
			h.br.WithdrawCommissioning(ctx)
			h.withdrawBLE(ctx)
			h.setAnnounced(0, 0)
		}
		h.logger.InfoContext(ctx, "commissioning.window.closed")
	}
	if bleCtx.Err() != nil {
		// Superseded: its BLE step may have been cut short, so the next
		// pass publishes even if it finds the same state.
		h.recorded = bridge.WindowState{}
	}
}

// openBasic opens the node's own window with creds as its credentials,
// advertised CM=1 under discriminator (see [Node.OpenBasicWindow]).
func (h *commissioningHost) openBasic(ctx context.Context, creds paseCredentials, discriminator uint16, codes pairingCodePair, timeout time.Duration) error {
	acceptor := h.newWindowPASE(creds, &basicWindow{host: h, discriminator: discriminator, codes: codes})
	return h.br.CommissioningWindow().OpenOwnWindowWith(ctx, timeout, acceptor)
}

// advertisement is the node's commissionable record, its device type
// resolved now: the configured one, else the one the endpoints served
// give (commissionableDeviceType).
func (h *commissioningHost) advertisement() bridge.CommissioningAdvertisement {
	adv := h.advert
	if adv.DeviceTypeID == 0 && h.deviceType != nil {
		adv.DeviceTypeID = h.deviceType.resolve()
	}
	return adv
}

// withRotatingID is adv with the RI of the window about to be advertised:
// each advertised window advances the lifetime counter once
// (rotatingDeviceID.next). Unchanged when the option is off.
func (h *commissioningHost) withRotatingID(ctx context.Context, adv bridge.CommissioningAdvertisement) bridge.CommissioningAdvertisement {
	if h.rotatingID != nil {
		adv.RotatingID = h.rotatingID(ctx)
	}
	return adv
}

// announce publishes adv and, once published, records what the node
// advertises.
func (h *commissioningHost) announce(ctx context.Context, adv bridge.CommissioningAdvertisement, event string) {
	if err := h.br.AnnounceCommissioning(ctx, adv); err != nil {
		h.logger.WarnContext(ctx, event, slog.Any("err", err))
		return
	}
	h.setAnnounced(adv.CommissioningMode, adv.Discriminator)
}

// bleStopTimeout bounds how long a window transition waits for the BLE
// advertisement to stop, and the node for the radio when it is
// commissioned.
const bleStopTimeout = 5 * time.Second

// followOnBLE advertises the own window adv announces over BLE while the
// node has no fabric — matter.js adds the BLE advertiser only to an
// uncommissioned node
// (packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:258-274
// at 2fc8945be), and its peripheral registers the GATT service only once it
// advertises (packages/nodejs-ble/src/BlenoBleServer.ts:237-242). A node with a fabric — committed or still
// under the fail-safe — advertises nothing over BLE; the GATT service and
// a central stay until the node is commissioned ([Node]'s
// leaveRadioWhenCommissioned).
func (h *commissioningHost) followOnBLE(ctx context.Context, adv bridge.CommissioningAdvertisement) {
	if !h.ble || h.fabricCount == nil {
		return
	}
	n, err := h.fabricCount(ctx)
	if err != nil || n > 0 {
		h.withdrawBLE(ctx)
	}
	if err != nil && ctx.Err() == nil {
		h.logger.WarnContext(ctx, "commissioning.ble.fabrics_unread", slog.Any("err", err))
		h.bleOwed.Store(true)
		h.retryBLE()
	}
	if err != nil || n > 0 {
		return
	}
	if err := h.br.StartBLE(ctx, adv); err != nil {
		h.logger.WarnContext(ctx, "commissioning.ble.start", slog.Any("err", err))
	}
}

// settleBLE publishes the window again when it is off BLE for want of a fabric count
// the store returns now, and reports whether nothing is owed any more.
func (h *commissioningHost) settleBLE(ctx context.Context, window *bridge.CommissioningWindow) (done bool) {
	if !h.bleOwed.Load() {
		return true
	}
	if _, err := h.fabricCount(ctx); err != nil {
		return false
	}
	h.recordAgain.Store(true)
	h.settleRecord(ctx, window)
	return !h.bleOwed.Load()
}

// withdrawBLE ends the BLE advertisement and leaves the GATT service
// alone ([bridge.Bridge.WithdrawBLE]): a window's end stops the
// advertisement (BleAdvertisement.ts:69-71), so a commissioning that runs
// over BLE when the window closes — the own window's timer runs whatever
// the fail-safe does — completes over the same link once PASE has bound a
// secure session to it; a connected central that has not completed PASE is
// disconnected. Without a radio it does nothing.
func (h *commissioningHost) withdrawBLE(ctx context.Context) {
	if !h.ble {
		return
	}
	stopCtx, cancel := clock.WithTimeout(ctx, h.clk, bleStopTimeout)
	defer cancel()
	if err := h.br.WithdrawBLE(stopCtx); err != nil {
		h.logger.WarnContext(ctx, "commissioning.ble.withdraw", slog.Any("err", err))
	}
}

// setAnnounced records the commissioning mode and discriminator of the
// published commissionable record (0, 0: none).
func (h *commissioningHost) setAnnounced(mode uint8, discriminator uint16) {
	h.announcedMu.Lock()
	h.announcedMode, h.announcedDiscriminator = mode, discriminator
	h.announcedMu.Unlock()
}

// notifyTransition hands the window after a transition to every
// OnWindowTransition, the configured one first, under ctx: the window's
// transition hook carries no request, so the node's run values.
func (h *commissioningHost) notifyTransition(ctx context.Context, window *bridge.CommissioningWindow) {
	if h.observers == nil {
		return
	}
	obs := h.observers()
	if !slices.ContainsFunc(obs, func(o Observers) bool { return o.OnWindowTransition != nil }) {
		return
	}
	snap := h.snapshot(window)
	for _, o := range obs {
		if fn := o.OnWindowTransition; fn != nil {
			observe(h.logger, "window_transition", func() { fn(ctx, snap) })
		}
	}
}

// observerContext is the context of a window observer: the node's run
// values.
func (h *commissioningHost) observerContext() context.Context {
	if h.runValues == nil {
		return context.Background() // no node: a test's bare host
	}
	return h.runValues()
}

// snapshot is the window as the node serves it now: what the window
// observer receives and [Node.Window] returns.
func (h *commissioningHost) snapshot(window *bridge.CommissioningWindow) WindowSnapshot {
	// One read of the window's state, so Open, Own, Generation, the
	// administrator's view and the timing describe one window (issue #657).
	st := window.Snapshot()
	snap := WindowSnapshot{
		Open:          st.Open,
		Own:           st.Own,
		Administrator: st.Administrator,
		Generation:    st.Generation,
	}
	if snap.Open {
		snap.OpenedAt, snap.Deadline, snap.Timeout = st.OpenedAt, st.Deadline, st.Timeout
		switch {
		case !snap.Own && snap.Administrator.Status == admdef.CommissioningWindowStatusBasicWindowOpen:
			snap.Kind = WindowAdministratorBasic
		case !snap.Own:
			snap.Kind = WindowEnhanced
		case h.basicOf(st.Generation) != nil:
			snap.Kind = WindowBasic
		default:
			snap.Kind = WindowOwn
		}
	}
	h.announcedMu.Lock()
	snap.CommissioningMode, snap.Discriminator = h.announcedMode, h.announcedDiscriminator
	h.announcedMu.Unlock()
	return snap
}

// reopenIfDecommissioned opens the node's own window once its last fabric is
// gone and no window is open (a rolled-back first commissioning leaves the
// node's own window open, which keeps its timer). With
// [Commissioning].WindowOnDemand it opens nothing: the window is the
// host's to open. afterAttemptCap: the window it follows closed at the
// failed-attempt limit, whose lockout the reopened one does not lift.
func (h *commissioningHost) reopenIfDecommissioned(ctx context.Context, st store.Fabrics, afterAttemptCap bool) {
	if h.onDemand {
		return
	}
	win := h.br.CommissioningWindow()
	if win == nil || win.IsOpen(ctx) {
		return
	}
	if recs, err := st.ListFabrics(ctx); err != nil || len(recs) > 0 {
		return
	}
	open := func() error { return win.OpenOwnWindow(ctx, 0) }
	if afterAttemptCap {
		open = func() error { return bridgeseam.Of(h.br).ReopenOwnWindow(ctx) }
	}
	if err := open(); err != nil {
		h.logger.WarnContext(ctx, "commissioning.own_window", slog.Any("err", err))
	}
}

// reopenAfterLockout opens the node's own window again in d, when the lockout
// of the failed attempts that closed it, the window of generation closed,
// ends: without it a node that has no fabric would stay without a window until
// its host or a restart opened one. The bridge opens it only if no window opened
// since and the host did not close it meanwhile
// (bridgeseam.Bridge.ReopenAfterLockout); a node that has a fabric by then
// opens none. matter.js opens none either way
// (BD-Matter-PASE-TimedLockout).
//
// A commissioning past PASE keeps its fail-safe when the window closes. One
// still under it in d is let finish first: its fabric may stay, or go with the
// rollback.
//
// One reopen is pending at a time. ctx is the window's lifetime
// (Node.windowLife): once Stop cancelled it nothing is armed, and Stop then
// stops what was ([commissioningHost.cancelReopen]).
func (h *commissioningHost) reopenAfterLockout(ctx context.Context, st store.Fabrics, closed uint64, d time.Duration) {
	h.reopenMu.Lock()
	defer h.reopenMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if h.reopenTimer != nil {
		h.reopenTimer.Stop()
	}
	h.reopenTimer = h.clk.AfterFunc(d, func() {
		h.unlessStopping(func() {
			if h.root.failSafe.FailSafeArmed() {
				h.reopenAfterLockout(ctx, st, closed, reopenPollInterval)
				return
			}
			recs, err := st.ListFabrics(ctx)
			if err == nil && len(recs) == 0 {
				err = bridgeseam.Of(h.br).ReopenAfterLockout(closed)
			}
			if err != nil {
				h.logger.WarnContext(ctx, "commissioning.own_window", slog.Any("err", err))
			}
		})
	})
}

// cancelReopen drops the pending reopen; Stop calls it once it cancelled the
// window's lifetime.
func (h *commissioningHost) cancelReopen() {
	h.reopenMu.Lock()
	defer h.reopenMu.Unlock()
	if h.reopenTimer != nil {
		h.reopenTimer.Stop()
	}
}

// WindowCredentials are the setup credentials of one [Node.OpenBasicWindow]
// window.
type WindowCredentials struct {
	// Discriminator is the 12-bit discriminator the window is advertised
	// under.
	Discriminator uint16
	// Passcode is the window's setup passcode; it must pass
	// setup.IsValidSetupPIN.
	Passcode uint32
	// PBKDFIterations is the SPAKE2+ PBKDF2 iteration count, within
	// [spake2.IterationsMin, spake2.IterationsMax] — the name and type of
	// [Commissioning].PBKDFIterations.
	PBKDFIterations uint32
	// Salt is the SPAKE2+ salt, spake2.PBKDFMinSaltSize to
	// spake2.PBKDFMaxSaltSize bytes.
	Salt []byte
	// Timeout is how long the window stays open; 0 is the node's own
	// window default (bridge.OwnWindowTimeoutUncommissioned while the node
	// has no fabric, bridge.OwnWindowTimeoutCommissioned once it has one).
	Timeout time.Duration
}

// ErrInvalidWindowCredentials wraps every [Node.OpenBasicWindow]
// credential failure.
var ErrInvalidWindowCredentials = errors.New("node: invalid window credentials")

// validate holds the credential checks [Config.Validate] applies to the
// configured commissioning secret.
func (c *WindowCredentials) validate() error {
	var errs []error
	if err := checkDiscriminator(c.Discriminator); err != nil {
		errs = append(errs, err)
	}
	if !validSetupPIN(c.Passcode) {
		errs = append(errs, errSetupPIN)
	}
	errs = append(errs, checkPBKDF(int64(c.PBKDFIterations), len(c.Salt))...)
	if c.Timeout < 0 {
		errs = append(errs, fmt.Errorf("node: timeout %s is negative", c.Timeout))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidWindowCredentials, err)
	}
	return nil
}

// OpenBasicWindow opens the node's own commissioning window with its own
// credentials: PASE runs against a verifier computed from creds
// (spake2.NewVerifierContext, the function commissioning/ uses), and the
// node is advertised with CM=1 under creds.Discriminator. The window is
// the node's own (Window().Kind is WindowBasic): it reads WindowNotOpen
// on the AdministratorCommissioning cluster, an administrator's
// OpenCommissioningWindow replaces it, and it closes on its timeout, on
// CommissioningComplete and on RevokeCommissioning. Opened while a basic
// window or the node's own window is open, it replaces that window; while
// an administrator's window is open it returns
// bridge.ErrAdministratorWindowOpen. [Node.OpenOwnWindow] while it is open
// ends it: the
// restarted window runs with the configured credentials and is advertised
// under the configured discriminator. Once it closes, the configured
// credentials are back: a node without a fabric reopens its own window
// under the configured discriminator (not with
// [Commissioning].WindowOnDemand), a commissioned node publishes no
// commissionable record until the next window — the facade's window
// semantics, unchanged. Before [Node.Start] completed it returns
// [ErrNotStarted], and from the first [Node.Stop] on [ErrStopped]; either
// way it opens nothing.
//
// matter.js has no per-window basic credentials: openBasicCommissioningWindow
// opens the window with the node's own passcode
// (packages/node/src/behaviors/administrator-commissioning/
// AdministratorCommissioningServer.ts:115-127), and DeviceCommissioner
// #openWindow advertises `discriminator ?? commissioningConfig.discriminator`
// (packages/protocol/src/protocol/DeviceCommissioner.ts:269-301 at 2fc8945be). This is a
// host extension, exposed as the facade's own API rather than as a cluster
// command.
func (n *Node) OpenBasicWindow(ctx context.Context, creds WindowCredentials) error {
	if n.stopBegan() {
		return ErrStopped
	}
	if !n.started.Load() {
		return ErrNotStarted
	}
	if err := creds.validate(); err != nil {
		return err
	}
	vc, err := spake2.NewVerifierContext(creds.Passcode, creds.Salt, int(creds.PBKDFIterations))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidWindowCredentials, err)
	}
	var codes pairingCodePair
	if codes.qr, codes.manual, err = n.PairingCodesFor(creds); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidWindowCredentials, err)
	}
	return stoppedAs(n.window.openBasic(ctx, suppliedCredentials(vc, int(creds.PBKDFIterations), slices.Clone(creds.Salt)), creds.Discriminator, codes, creds.Timeout))
}

// stoppedAs is err with the bridge's ErrStopped — its window refused an
// open once br.Stop stopped it — reported as the node's [ErrStopped].
func stoppedAs(err error) error {
	if errors.Is(err, bridge.ErrStopped) {
		return ErrStopped
	}
	return err
}

// OpenOwnWindow opens the node's own commissioning window with the
// configured credentials ([Config].Commissioning) and advertises it with
// CM=1 under the configured discriminator — the window an uncommissioned
// node opens at Start, and again by itself when the lockout ends that too many
// failed pairing attempts in it engaged. timeout 0 is 48 h while the node has no fabric and
// 15 min once it has one; a negative timeout is refused and opens nothing. Invoked while the node's own or a basic window
// is open, it restarts the own window; while an administrator's window is
// open it returns [ErrAdministratorWindowOpen]; while
// [Node.SetCommissioningBlocked] holds an error it wraps
// [ErrCommissioningBlocked].
//
// Mirrors matter.js DeviceCommissioner.allowBasicCommissioning
// (packages/protocol/src/protocol/DeviceCommissioner.ts:129-136 at
// 2fc8945be), which opens the window with the node's configured passcode; ADR
// 0025 principle 3 (the window's wiring stays behind [Node.Bridge]). Before
// [Node.Start] completed it returns [ErrNotStarted], and from the first
// [Node.Stop] on [ErrStopped]; either way it opens nothing — a node with
// [Commissioning].WindowOnDemand opens its window here, after Start.
func (n *Node) OpenOwnWindow(ctx context.Context, timeout time.Duration) error {
	if n.stopBegan() {
		return ErrStopped
	}
	if !n.started.Load() {
		return ErrNotStarted
	}
	// The bridge reads a timeout <= 0 as the default; a negative one is
	// the host's error, refused as [Node.OpenBasicWindow] refuses one, and
	// opens nothing.
	if timeout < 0 {
		return fmt.Errorf("node: OpenOwnWindow: timeout %s is negative", timeout)
	}
	return stoppedAs(n.br.CommissioningWindow().OpenOwnWindow(ctx, timeout))
}

// CloseWindow closes the commissioning window — the node's own, one of
// [Node.OpenBasicWindow] or an administrator's: the PASE acceptor goes and the commissionable record is withdrawn, while
// a PASE session already established and an armed fail-safe are left to
// their commissioner. Without an open window it does nothing, but for a node
// whose own window too many failed attempts closed: that window then does not
// come back when their lockout ends. A node
// without a fabric that closes a basic window reopens its own window, as
// when that window closes on its timeout (unless
// [Commissioning].WindowOnDemand leaves the window to the host). It
// returns ctx.Err() when ctx is done before the call, [ErrNotStarted]
// before [Node.Start] completed, and [ErrStopped] from the first
// [Node.Stop] on.
//
// Mirrors matter.js DeviceCommissioner.endCommissioning
// (packages/protocol/src/protocol/DeviceCommissioner.ts:351-359 at 2fc8945be), whose
// #closeWindow removes the PASE commissioner and exits commissioning mode
// (:318-334); ADR 0025 principle 3.
func (n *Node) CloseWindow(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n.stopBegan() {
		return ErrStopped
	}
	if !n.started.Load() {
		return ErrNotStarted
	}
	n.br.CommissioningWindow().CloseFor(bridge.WindowClosedByHost)
	return nil
}
