// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/datatype"
)

// windowKind is what a commissioning window is, or that none is open.
type windowKind uint8

const (
	// windowClosed: no window is open.
	windowClosed windowKind = iota
	// windowOwn: the node opened it itself
	// ([CommissioningWindow.OpenOwnWindow]). The AdministratorCommissioning
	// cluster reads WindowNotOpen, an administrator's window replaces it
	// instead of answering Busy, and RevokeCommissioning closes it — matter.js
	// keeps byAdministrator false for it
	// (packages/protocol/src/protocol/DeviceCommissioner.ts:230-243 at
	// 2fc8945be).
	windowOwn
	// windowAdminBasic: an administrator's OpenBasicCommissioningWindow, with
	// the node's own passcode.
	windowAdminBasic
	// windowAdminEnhanced: an administrator's OpenCommissioningWindow, with a
	// verifier of its own.
	windowAdminEnhanced
	// windowJointFabric: an enhanced window a Joint Fabric administrator
	// opened, which the node advertises CM=3 (connectedhomeip
	// src/app/server/CommissioningWindowManager.cpp:534 at 043d5633).
	windowJointFabric
)

// supplied reports a window whose passcode verifier the administrator
// supplied.
func (k windowKind) supplied() bool { return k == windowAdminEnhanced || k == windowJointFabric }

// windowState is a commissioning window as it stands, the acceptor that takes
// its pairings included: one value, replaced as a whole under the window's
// lock, so whoever reads it reads one window.
type windowState struct {
	kind windowKind
	// generation names the window open now, or the last one: every open is
	// another window, a restart of the node's own included, as matter.js makes
	// another CommissioningWindow object
	// (packages/protocol/src/protocol/DeviceCommissioner.ts:274-298 at
	// 2fc8945be).
	generation uint64
	openedAt   time.Time
	timeout    time.Duration
	// discriminator, adminFabric and adminVendor are an administrator's; a
	// fabric or vendor of 0 is null on the cluster.
	discriminator uint16
	adminFabric   datatype.FabricIndex
	adminVendor   datatype.VendorID
	// acceptor takes the pairings of the window, nil when the host's standing
	// acceptor does ([CommissioningWindow.SetPaseAcceptorSource]).
	acceptor PaseAcceptor
	// closeReason is why the last window closed.
	closeReason WindowCloseReason
	// reopenFor is how long the node's own window lasts when it comes back
	// after the lockout whose attempts closed it: what the closed one was
	// opened for. 0 for none: another reason closed the window, it was an
	// administrator's, or the host closed or revoked it since
	// ([CommissioningWindow.reopenAfterLockout]).
	reopenFor time.Duration
}

func (s windowState) open() bool { return s.kind != windowClosed }

func (s windowState) own() bool { return s.kind == windowOwn }

// byAdministrator reports an open window an administrator opened.
func (s windowState) byAdministrator() bool { return s.open() && !s.own() }

// administrator is what the AdministratorCommissioning cluster reads:
// matter.js keeps its window state for administrators' windows only
// (packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:99-112
// at 2fc8945be).
func (s windowState) administrator() core.WindowStatusSnapshot {
	if !s.byAdministrator() {
		return core.WindowStatusSnapshot{}
	}
	status := admdef.CommissioningWindowStatusEnhancedWindowOpen
	if s.kind == windowAdminBasic {
		status = admdef.CommissioningWindowStatusBasicWindowOpen
	}
	return core.WindowStatusSnapshot{Status: status, AdminFabricIndex: s.adminFabric, AdminVendorID: s.adminVendor}
}

// public is the state as a host reads it.
func (s windowState) public() WindowState {
	st := WindowState{Generation: s.generation, Administrator: s.administrator(), CloseReason: s.closeReason}
	if s.open() {
		st.Open, st.Own = true, s.own()
		st.OpenedAt, st.Deadline, st.Timeout = s.openedAt, s.openedAt.Add(s.timeout), s.timeout
		st.SuppliedVerifier, st.JointFabric = s.kind.supplied(), s.kind == windowJointFabric
		st.Discriminator = s.discriminator
	}
	return st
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
	// verifier of its own; JointFabric: it is a joint commissioning window.
	// Discriminator is the one an administrator's window was opened with, 0
	// for the node's own. Zero while none is open.
	SuppliedVerifier, JointFabric bool
	Discriminator                 uint16
	// CloseReason is why the last window closed, "" before the first
	// close and while a window is open.
	CloseReason WindowCloseReason
}

// WindowCloseReason is why a commissioning window closed. Neither
// reference keeps it: matter.js's #closeWindow logs the end with no reason
// (packages/protocol/src/protocol/DeviceCommissioner.ts:318-334 at
// 2fc8945be), and connectedhomeip's Cleanup hands its delegate none
// (src/app/server/CommissioningWindowManager.cpp:159-163 at 043d5633). The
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
	// WindowClosedShutdown: the bridge stopped.
	WindowClosedShutdown WindowCloseReason = "shutdown"
)

// current is the window's state now.
func (w *CommissioningWindow) current() windowState {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.state
}

// Snapshot is the window under one read lock: whether it is open and the
// node's own, its generation (with none open, the last window's), its
// AdministratorCommissioning view, its timing and what an administrator
// opened it with. Read apart, those could straddle a transition and describe two windows (issue #657).
func (w *CommissioningWindow) Snapshot() WindowState { return w.current().public() }

// Discriminator returns the 12-bit discriminator of the open
// administrator's window: 0 when no window is open, and during the node's
// own window, which an administrator did not open.
func (w *CommissioningWindow) Discriminator() uint16 { return w.Snapshot().Discriminator }

// RequestedDurationSeconds returns the duration the currently-open window
// was opened with (0 when closed), at most 65535. It is not a Matter wire
// attribute — the AdministratorCommissioning cluster's WindowStatus carries no
// duration — and serves a client that restores its countdown after a reload.
func (w *CommissioningWindow) RequestedDurationSeconds() uint16 {
	return uint16(min(w.Snapshot().Timeout/time.Second, 1<<16-1)) //nolint:gosec // clamped to uint16
}

// Timing returns when the open window was opened, when its timer closes it
// and the timeout it was opened with, all on the window's clock
// ([CommissioningWindow.SetClock]); zero values while no window is open. A
// window the node restarts (OpenOwnWindow on an open own window) reports
// the restart. Unlike [CommissioningWindow.RequestedDurationSeconds] the
// timeout is not clamped to 16 bits, so the node's own 48-hour window
// reads as it runs.
func (w *CommissioningWindow) Timing() (openedAt, deadline time.Time, timeout time.Duration) {
	st := w.Snapshot()
	return st.OpenedAt, st.Deadline, st.Timeout
}

// IsJointFabric reports whether the open window is a joint commissioning
// window ([core.WindowKindJointFabric]).
func (w *CommissioningWindow) IsJointFabric() bool { return w.Snapshot().JointFabric }

// HasSuppliedVerifier reports whether the open window is one an administrator
// opened with a PASE verifier of its own, which a node advertises CM=2.
func (w *CommissioningWindow) HasSuppliedVerifier() bool { return w.Snapshot().SuppliedVerifier }

// IsOwnWindow reports whether the open window is one the node opened itself
// ([CommissioningWindow.OpenOwnWindow]), which a node advertises CM=1.
func (w *CommissioningWindow) IsOwnWindow() bool { return w.Snapshot().Own }

// IsOpen reports whether a commissioning window is open, whoever opened it:
// an administrator or the node itself
// ([CommissioningWindow.OpenOwnWindow]). Mirrors matter.js
// DeviceCommissioner.windowStatus, which GeneralCommissioningServer's
// ArmFailSafe guard and AdministratorCommissioningServer.revokeCommissioning
// consult. It implements [core.AnyWindowReporter]; ctx is not read (the
// window is the bridge's own state).
func (w *CommissioningWindow) IsOpen(context.Context) bool { return w.isOpen() }

// isOpen is [CommissioningWindow.IsOpen] for the bridge's own callers.
func (w *CommissioningWindow) isOpen() bool { return w.current().open() }

// windowGeneration returns the generation of the window open now and
// whether one is open; with none open, the last window's.
func (w *CommissioningWindow) windowGeneration() (generation uint64, open bool) {
	st := w.current()
	return st.generation, st.open()
}

// CurrentWindow implements [core.WindowController]. Returns the
// snapshot the AdministratorCommissioning cluster reads attributes
// from. ctx is not read: the snapshot is the bridge's own state.
func (w *CommissioningWindow) CurrentWindow(context.Context) core.WindowStatusSnapshot {
	return w.current().administrator()
}
