// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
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
// two into the node's PASE provider and advertisement (ported from
// examples/reference-bridge/commissioning.go). Mirrors matter.js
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
	baseline *bridge.PerExchangePaseProvider // the configured-passcode provider
	salts    *windowSalt                     // the baseline's salt, drawn per window open
	// responderParams is what the window's PASE adapters advertise
	// (security.go responderSessionParams).
	responderParams *sessionparams.Parameters
	advert          bridge.CommissioningAdvertisement
	// deviceType is the record's device type when advert carries none
	// ([ProductDescription].DeviceType zero).
	deviceType *commissionableDeviceType
	// installMu guards active, stopped and acceptor.
	installMu sync.Mutex
	active    *bridge.PerExchangePaseProvider // the window's provider, nil between windows
	// acceptor is the provider attached to the bridge last ([setAcceptor]),
	// nil for none.
	acceptor *bridge.PerExchangePaseProvider
	// testAfterInstall, a test seam, runs in openBasic between the
	// install of its acceptor and the record of its window; nil outside
	// tests.
	testAfterInstall func()
	// stopped: stop ran; no verifier is installed from then on, so no
	// provider and no reaper outlive the node (review II, R2-P2-stop-02).
	stopped bool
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

	// basicMu guards basic.
	basicMu sync.Mutex
	basic   *basicWindow // the open OpenBasicWindow window, nil without one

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

	// onWindow is the pairing recorder's view of every transition
	// (pairRecorder.window), with the state the transition left; nil:
	// none.
	onWindow func(*bridge.CommissioningWindow, bridge.WindowState)
}

// wireCommissioningWindow builds the window, gives it to the bridge and the
// cluster, and installs the hooks. Called once the session manager and the
// configured PASE provider exist.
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
	// registry by itself, each by id once it is idle (F-b25ed960-56).
	window.SetPaseVerifierInstaller(h)
	// The facade's callback is the window's first: the window is not yet
	// reachable by a host ([Node.Bridge] hands it out after New), so every
	// host callback registers after it, runs after it and cannot remove it
	// — the stop is dropped.
	//
	// Registered through the seam, so each transition hands over the state
	// it left, taken where it changed: the pairing recorder records that
	// state, not one a later transition may have moved.
	bridgeseam.Of(h.br).OnWindowTransition(func(state any) {
		//nolint:contextcheck // the hook fires on a window transition, outside any request; the announce is bounded by the node's lifetime
		reopen := h.transition(ctx, window)
		// The host's observer runs after the facade's handling, the pairing
		// recorder after it.
		h.notifyTransition(h.observerContext(), window) //nolint:contextcheck // the transition carries no request: the observers get the node's run values, not the window's lifetime
		if st, ok := state.(bridge.WindowState); ok && h.onWindow != nil {
			h.onWindow(window, st)
		}
		if reopen && ctx.Err() == nil {
			// A basic window closed on a node without a fabric: the node's
			// own window with the configured credentials comes back, as at
			// start. After the observer saw the close, so the host sees
			// close, then open.
			h.reopenIfDecommissioned(ctx, st) //nolint:contextcheck // as above
		}
	})
	return nil
}

// transition is the facade's handling of a window transition: the PASE
// acceptor and the commissionable record follow the window. It reports
// whether a [Node.OpenBasicWindow] window just closed with no other window
// open, after which the caller restores the node's own window if the node
// has no fabric.
//
// ctx is the window's lifetime (Node.windowLife), which Stop cancels
// first: once it is done the transition switches the PASE acceptor only.
// The record and the radio are Stop's — br.Stop withdraws every record
// and stops the BLE advertisement — so no announce, withdraw or BLE step
// runs under the cancelled lifetime (review II, R2-P2-stop-04).
func (h *commissioningHost) transition(ctx context.Context, window *bridge.CommissioningWindow) (reopen bool) {
	live := ctx.Err() == nil
	snap := window.CurrentWindow(ctx)
	basic := h.currentBasic()
	endedBasic := false
	if basic != nil && !window.IsOwnWindow() {
		// The basic window closed, or an administrator's replaced it: its
		// acceptor goes (the configured one is not attached here — the
		// branches below decide what the window now accepts).
		h.endBasic(basic)
		basic, endedBasic = nil, true
	}
	if window.IsOwnWindow() {
		if basic != nil && !h.consumeOpening(basic) {
			// The own window was (re)opened directly
			// ([Node.OpenOwnWindow]) while a basic window
			// was open: the basic window ends, and the restarted window
			// runs with the configured credentials and discriminator.
			h.endBasic(basic)
			basic = nil
		}
		// The node's own window: PASE with the configured passcode,
		// advertised CM=1 (matter.js allowBasicCommissioning) — or, for
		// the transition OpenBasicWindow's own open fires, the basic
		// window's acceptor (installed, so attachPase leaves it) and its
		// discriminator.
		h.renewSalt(window)
		h.attachPase(h.baseline)
		adv := h.advertisement()
		if basic != nil {
			adv.Discriminator = basic.discriminator
		}
		if live {
			adv = h.withRotatingID(ctx, adv)
			h.announce(ctx, adv, "commissioning.own_window.announce")
			h.followOnBLE(ctx, adv)
		}
		h.logger.InfoContext(ctx, "commissioning.own_window.open", slog.Int("discriminator", int(adv.Discriminator)))
		return false
	}
	if snap.Status == admdef.CommissioningWindowStatusEnhancedWindowOpen && window.HasSuppliedVerifier() {
		adv := h.advertisement()
		adv.Discriminator = window.Discriminator()
		adv.CommissioningMode = 2 // §4.3.1.3 CM=2: enhanced window opened by an admin
		if window.IsJointFabric() {
			// CM=3: a joint commissioning window (connectedhomeip
			// CommissioningWindowManager.cpp:491, kEnabledJointFabric).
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
		return false
	}
	if snap.Status == admdef.CommissioningWindowStatusBasicWindowOpen {
		// An administrator's basic window (OpenBasicCommissioningWindow,
		// the BC feature): PASE with the configured passcode and the
		// commissionable record under the configured discriminator, CM=1
		// — matter.js allowBasicCommissioning builds the PASE server from
		// the node's own passcode (DeviceCommissioner.ts:129-136 at
		// db91886c) and #open advertises the configured discriminator
		// (:269-289), the status BasicWindowOpen.
		h.renewSalt(window)
		h.attachPase(h.baseline)
		if live {
			h.announce(ctx, h.withRotatingID(ctx, h.advertisement()), "commissioning.basic_window.announce")
			h.withdrawBLE(ctx)
		}
		h.logger.InfoContext(ctx, "commissioning.basic_window.open", slog.Int("discriminator", int(h.advert.Discriminator)))
		return false
	}
	if snap.Status == admdef.CommissioningWindowStatusWindowNotOpen {
		// No window: no PASE acceptor and no commissionable record
		// (matter.js #closeWindow: removePaseCommissioner,
		// exitCommissioningMode).
		h.attachPase(nil)
		h.salts.end()
		if live {
			h.br.WithdrawCommissioning(ctx)
			h.withdrawBLE(ctx)
			h.setAnnounced(0, 0)
		}
		h.logger.InfoContext(ctx, "commissioning.window.closed")
		return endedBasic && !window.IsOpen(ctx)
	}
	return false
}

// basicWindow is an open [Node.OpenBasicWindow] window: the discriminator
// it is advertised under and the restore of its PASE acceptor.
type basicWindow struct {
	discriminator uint16
	// codes are the window's QR payload and manual code
	// ([Node.WindowCodes]), encoded from its credentials at the open.
	codes   pairingCodePair
	restore func()
	// opening marks the window until the transition its own
	// OpenOwnWindow fires has consumed it (guarded by basicMu).
	opening bool
}

// consumeOpening reports whether b was marked opening, clearing the mark.
func (h *commissioningHost) consumeOpening(b *basicWindow) bool {
	h.basicMu.Lock()
	defer h.basicMu.Unlock()
	was := b.opening
	b.opening = false
	return was
}

// currentBasic returns the open basic window, nil without one.
func (h *commissioningHost) currentBasic() *basicWindow {
	h.basicMu.Lock()
	defer h.basicMu.Unlock()
	return h.basic
}

// endBasic removes b's acceptor once, if b is still the open basic window.
func (h *commissioningHost) endBasic(b *basicWindow) {
	h.basicMu.Lock()
	if h.basic != b {
		h.basicMu.Unlock()
		return
	}
	h.basic = nil
	h.basicMu.Unlock()
	b.restore()
}

// openBasic opens the node's own window with vc as its PASE acceptor,
// advertised CM=1 under discriminator (see [Node.OpenBasicWindow]).
func (h *commissioningHost) openBasic(ctx context.Context, vc *spake2.VerifierContext, iterations uint32, salt []byte, discriminator uint16, codes pairingCodePair, timeout time.Duration) error {
	window := h.br.CommissioningWindow()
	// Checked under the install's lock, in the install, which would
	// replace the administrator's acceptor: an administrator's window
	// opens before its verifier is installed under the same lock, so
	// one that opens after this check installs its acceptor after this
	// one, and the basic window's open then fails without detaching it
	// (review II, R2-P6-conc-2413).
	adminOpen := func() error {
		if window.IsOpen(ctx) && !window.IsOwnWindow() {
			return bridge.ErrAdministratorWindowOpen
		}
		return nil
	}
	//nolint:contextcheck // the provider outlives this call; the adapters it builds carry no ctx of their own (as InstallVerifier's)
	restore, err := h.installVerifierContext(vc, iterations, salt, adminOpen)
	if err != nil {
		return err
	}
	if h.testAfterInstall != nil {
		h.testAfterInstall()
	}
	b := &basicWindow{discriminator: discriminator, codes: codes, restore: restore, opening: true}
	h.basicMu.Lock()
	prev := h.basic
	h.basic = b
	h.basicMu.Unlock()
	if prev != nil {
		// A basic window replaced by the next: its provider stops (the
		// new one is installed already, so its restore leaves the
		// bridge's acceptor alone).
		prev.restore()
	}
	if err := window.OpenOwnWindow(ctx, timeout); err != nil {
		h.endBasic(b)
		return err
	}
	return nil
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
// uncommissioned node (ServerNetworkRuntime.ts:255-275 at db91886c), and
// its peripheral registers the GATT service only once it advertises
// (BlenoBleServer.ts:224-231). A node with a fabric — committed or still
// under the fail-safe — advertises nothing over BLE; the GATT service and
// a central stay until the node is commissioned ([Node]'s
// leaveRadioWhenCommissioned).
func (h *commissioningHost) followOnBLE(ctx context.Context, adv bridge.CommissioningAdvertisement) {
	if !h.ble || h.fabricCount == nil {
		return
	}
	if n, err := h.fabricCount(ctx); err != nil || n > 0 {
		h.withdrawBLE(ctx)
		return
	}
	if err := h.br.StartBLE(ctx, adv); err != nil {
		h.logger.WarnContext(ctx, "commissioning.ble.start", slog.Any("err", err))
	}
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
		case h.currentBasic() != nil:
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

// renewSalt gives the window open now a fresh PBKDF salt for the
// configured passcode, once per open ([windowSalt]; decision 251). A
// failed draw keeps the previous salt and is logged.
func (h *commissioningHost) renewSalt(window *bridge.CommissioningWindow) {
	if h.salts == nil {
		return
	}
	openedAt, _, _ := window.Timing()
	if err := h.salts.renew(openedAt); err != nil {
		h.logger.Warn("commissioning.salt", slog.Any("err", err))
	}
}

// attachPase makes p the bridge's PASE acceptor (nil: none) unless an
// administrator's verifier window has its own installed.
func (h *commissioningHost) attachPase(p *bridge.PerExchangePaseProvider) {
	h.installMu.Lock()
	defer h.installMu.Unlock()
	if h.active != nil {
		return
	}
	h.setAcceptor(p)
}

// setAcceptor attaches p as the bridge's PASE acceptor (nil: none);
// installMu is held.
func (h *commissioningHost) setAcceptor(p *bridge.PerExchangePaseProvider) {
	h.acceptor = p
	if p == nil {
		h.br.AttachPaseHandlerProvider(nil)
		return
	}
	h.br.AttachPaseHandlerProvider(p.Resolve)
}

// reopenIfDecommissioned opens the node's own window once its last fabric is
// gone and no window is open (a rolled-back first commissioning leaves the
// node's own window open, which keeps its timer). With
// [Commissioning].WindowOnDemand it opens nothing: the window is the
// host's to open.
func (h *commissioningHost) reopenIfDecommissioned(ctx context.Context, st store.Fabrics) {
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
	if err := win.OpenOwnWindow(ctx, 0); err != nil {
		h.logger.WarnContext(ctx, "commissioning.own_window", slog.Any("err", err))
	}
}

// InstallVerifier implements [bridge.PaseVerifierInstaller]: for the
// window's lifetime, PASE runs against the commissioner's verifier.
func (h *commissioningHost) InstallVerifier(verifier []byte, iterations uint32, salt []byte) (func(), error) {
	const want = spake2.VerifierW0Size + spake2.VerifierLSize // 97 bytes, Matter §3.10.5
	if len(verifier) != want {
		return nil, fmt.Errorf("node: PAKE passcode verifier is %d bytes, want %d", len(verifier), want)
	}
	vc, err := spake2.NewVerifierFromValue(verifier[:spake2.VerifierW0Size], verifier[spake2.VerifierW0Size:])
	if err != nil {
		return nil, fmt.Errorf("PAKE passcode verifier: %w", err)
	}
	return h.installVerifierContext(vc, iterations, salt, nil)
}

// installVerifierContext makes a PASE acceptor over vc the bridge's until
// the returned restore runs: the path both an administrator's verifier
// (InstallVerifier) and [Node.OpenBasicWindow]'s credentials take. Once
// stop ran it installs nothing and returns [ErrStopped]: a window opened
// while the node stops has no acceptor and starts no reaper (review II,
// R2-P2-stop-02). refuse, when set, runs under the install's lock first,
// and its error installs nothing.
func (h *commissioningHost) installVerifierContext(vc *spake2.VerifierContext, iterations uint32, salt []byte, refuse func() error) (restore func(), err error) {
	h.installMu.Lock()
	defer h.installMu.Unlock()
	if h.stopped {
		return nil, ErrStopped
	}
	if refuse != nil {
		if err := refuse(); err != nil {
			return nil, err
		}
	}
	provider := bridge.NewPerExchangePaseProvider(func() *bridge.PaseAdapter {
		adapter, err := buildPaseAdapterFromContext(h.life, h.sessions, h.root, vc, salt, int(iterations), h.responderParams)
		if err != nil {
			h.logger.Warn("pase.window.build_failed", slog.Any("err", err))
			return nil
		}
		return adapter
	})
	provider.SetClock(h.br.Clock())
	// On the node's lifetime: a provider no restore stops ends with the
	// node.
	provider.StartReaper(h.life, handshakeReapInterval, handshakeAdapterTTL)

	if h.active != nil {
		h.active.Stop()
	}
	h.active = provider
	h.setAcceptor(provider)
	h.logger.Info("pase.window.verifier_installed", slog.Int("iterations", int(iterations)))

	return func() {
		h.installMu.Lock()
		defer h.installMu.Unlock()
		if h.active == provider {
			// Back to the acceptor the window open now takes: the
			// configured one for a window that carries no verifier of its
			// own (the node's own, an administrator's basic window), none
			// otherwise. The window's transition hook attaches the same,
			// but it may have run while this provider was still active —
			// an administrator's basic window opening between a basic
			// window's install and its open, whose attachPase left the
			// window without an acceptor (review II, R3-conc-3751).
			h.active = nil
			h.setAcceptor(h.idleAcceptor())
		}
		provider.Stop()
		h.logger.Info("pase.window.verifier_restored")
	}, nil
}

// idleAcceptor is the acceptor the window open now takes with no window
// provider active: the configured one while a window without a supplied
// verifier is open, nil otherwise.
func (h *commissioningHost) idleAcceptor() *bridge.PerExchangePaseProvider {
	w := h.br.CommissioningWindow()
	if w == nil || !w.IsOpen(context.Background()) || w.HasSuppliedVerifier() { // no request: the window's own state, ctx not read
		return nil
	}
	return h.baseline
}

// stop ends a window provider still running at shutdown; no verifier is
// installed afterwards.
func (h *commissioningHost) stop() {
	h.installMu.Lock()
	defer h.installMu.Unlock()
	h.stopped = true
	if h.active != nil {
		h.active.Stop()
		h.active = nil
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
// (spake2.NewVerifierContext, the function commissioning/ uses) and
// installed through the path an administrator's verifier takes, and the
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
// AdministratorCommissioningServer.ts:105-121), and DeviceCommissioner
// #openWindow advertises `discriminator ?? commissioningConfig.discriminator`
// (packages/protocol/src/protocol/DeviceCommissioner.ts:236-256). This is a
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
	return stoppedAs(n.window.openBasic(ctx, vc, creds.PBKDFIterations, append([]byte(nil), creds.Salt...), creds.Discriminator, codes, creds.Timeout))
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
// node opens at Start. timeout 0 is 48 h while the node has no fabric and
// 15 min once it has one; a negative timeout is refused and opens nothing. Invoked while the node's own or a basic window
// is open, it restarts the own window; while an administrator's window is
// open it returns [ErrAdministratorWindowOpen]; while
// [Node.SetCommissioningBlocked] holds an error it wraps
// [ErrCommissioningBlocked].
//
// Mirrors matter.js DeviceCommissioner.allowBasicCommissioning
// (packages/protocol/src/protocol/DeviceCommissioner.ts:129-136 at
// db91886c), which
// opens the window with the node's configured passcode; ADR 0025 principle
// 3 (the window's wiring stays behind [Node.Bridge]). Before [Node.Start]
// completed it returns [ErrNotStarted], and from the first [Node.Stop] on
// [ErrStopped]; either way it opens nothing — a node with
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
	// opens nothing (review II, R4-api-4752).
	if timeout < 0 {
		return fmt.Errorf("node: OpenOwnWindow: timeout %s is negative", timeout)
	}
	return stoppedAs(n.br.CommissioningWindow().OpenOwnWindow(ctx, timeout))
}

// CloseWindow closes the open commissioning window, whoever opened it —
// the node's own, a [Node.OpenBasicWindow] window or an administrator's:
// the PASE acceptor goes and the commissionable record is withdrawn, while
// a PASE session already established and an armed fail-safe are left to
// their commissioner. Without an open window it does nothing. A node
// without a fabric that closes a basic window reopens its own window, as
// when that window closes on its timeout (unless
// [Commissioning].WindowOnDemand leaves the window to the host). It
// returns ctx.Err() when ctx is done before the call, [ErrNotStarted]
// before [Node.Start] completed, and [ErrStopped] from the first
// [Node.Stop] on.
//
// Mirrors matter.js DeviceCommissioner.endCommissioning ("Close the open
// commissioning window, whoever opened it",
// packages/protocol/src/protocol/DeviceCommissioner.ts:315-325), whose
// #closeWindow removes the PASE commissioner and exits commissioning mode
// (:283-297); ADR 0025 principle 3.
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
