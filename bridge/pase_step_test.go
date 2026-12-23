// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// openSessions is a session registry that lists what is open.
type openSessions struct{ *sessionListingRegistry }

func (r openSessions) open(id datatype.SessionID) {
	r.listMu.Lock()
	defer r.listMu.Unlock()
	r.sessions = append(r.sessions, operational.SessionInfo{SessionID: id, IsPASE: true})
}

func (r openSessions) Close(id datatype.SessionID) error {
	r.listMu.Lock()
	r.sessions = slices.DeleteFunc(r.sessions, func(s operational.SessionInfo) bool { return s.SessionID == id })
	r.listMu.Unlock()
	return r.sessionListingRegistry.Close(id)
}

// lastStep is a PASE handler whose Pake3 establishes the session id and
// arms its fail-safe, with before and after run around it.
type lastStep struct {
	noopPaseHandler
	establish     func() error
	before, after func()
	id            datatype.SessionID
	established   bool
}

func (h *lastStep) ProcessPake3([]byte) (mrp.HandshakeReply, error) {
	if h.before != nil {
		h.before()
	}
	if err := h.establish(); err != nil {
		return mrp.HandshakeReply{}, err
	}
	h.established = true
	if h.after != nil {
		h.after()
	}
	return mrp.HandshakeReply{Opcode: mrp.SCOpcodeStatusReport, Payload: secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)}, nil
}

// step names the session the Pake3 established, as the module's adapter does.
func (h *lastStep) step(stage paseStage, payload []byte) (stepResult, error) {
	res, err := hostPaseHandler{h}.step(stage, payload)
	if stage == paseAwaitPake3 && res.outcome == stepEstablished {
		res.session = h.id
	}
	return res, err
}

// thenOnce is the window's fail-safe expirer that runs then after the first
// expiry: a revoke has closed the PASE sessions and ended their fail-safe
// by then, and not closed the window.
type thenOnce struct {
	FailSafeExpirer
	then func()
}

func (e *thenOnce) ExpireFailSafeArmedOverPASE(ctx context.Context) {
	e.FailSafeExpirer.ExpireFailSafeArmedOverPASE(ctx)
	if then := e.then; then != nil {
		e.then = nil
		then()
	}
}

// TestLateSessionGoesWithItsWindow: a commissioning window closes while the
// Pake3 of a pairing is handled. Whatever order the two end in, a revoke
// leaves neither the pairing's session nor its fail-safe; another close
// ends the pairing whose last message is still being handled, and leaves a
// session established before it.
func TestLateSessionGoesWithItsWindow(t *testing.T) {
	t.Parallel()
	const id = datatype.SessionID(0x4711)
	revoke := func(t *testing.T, w *CommissioningWindow) {
		t.Helper()
		if err := w.RevokeWindow(t.Context()); err != nil {
			t.Error(err)
		}
	}
	timeout := func(_ *testing.T, w *CommissioningWindow) { w.CloseFor(WindowClosedTimeout) }
	for name, tc := range map[string]struct {
		run  func(t *testing.T, w *CommissioningWindow, h *lastStep, pake3 func())
		kept bool
	}{
		"revoked before it establishes": {run: func(t *testing.T, w *CommissioningWindow, h *lastStep, pake3 func()) {
			t.Helper()
			h.before = func() { revoke(t, w) }
			pake3()
		}},
		"revoked once it established": {run: func(t *testing.T, w *CommissioningWindow, h *lastStep, pake3 func()) {
			t.Helper()
			h.after = func() { revoke(t, w) }
			pake3()
		}},
		"completed while the revoke runs": {run: func(t *testing.T, w *CommissioningWindow, _ *lastStep, pake3 func()) {
			t.Helper()
			w.SetFailSafeExpirerForTest(&thenOnce{w.failSafeExpirer, pake3})
			revoke(t, w)
		}},
		"completed while the revoke meets a closed window": {run: func(t *testing.T, w *CommissioningWindow, _ *lastStep, pake3 func()) {
			t.Helper()
			w.SetFailSafeExpirerForTest(&thenOnce{w.failSafeExpirer, func() {
				pake3()
				timeout(t, w)
			}})
			revoke(t, w)
		}},
		"timed out before it establishes": {run: func(t *testing.T, w *CommissioningWindow, h *lastStep, pake3 func()) {
			t.Helper()
			h.before = func() { timeout(t, w) }
			pake3()
		}},
		"timed out afterwards": {kept: true, run: func(t *testing.T, w *CommissioningWindow, _ *lastStep, pake3 func()) {
			t.Helper()
			pake3()
			timeout(t, w)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newAttemptRig(t, newStartedBridge(t))
				reg := openSessions{newSessionListingRegistry()}
				r.b.AttachSessionRegistry(reg)
				r.w.OnTransition(func(WindowState) {
					if !r.w.isOpen() {
						r.b.AttachPaseHandlerProvider(nil)
					}
				})
				r.openEnhanced(t)
				h := &lastStep{id: id, establish: func() error {
					reg.open(id)
					return r.fs.ArmOnPaseSession(t.Context(), id)
				}}
				r.b.attachSharedPaseHandler(h)
				beginPase(t, r.b, scKey(1))
				tc.run(t, r.w, h, func() {
					if err := r.b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodePake3, 1, false, 0), nil); err != nil {
						t.Errorf("Pake3: %v", err)
					}
				})
				if !h.established {
					t.Fatal("the Pake3 never ran")
				}
				if got := len(reg.Sessions()) != 0; got != tc.kept {
					t.Errorf("PASE session open: %v, want %v", got, tc.kept)
				}
				if got := r.gc.FailSafeArmed(); got != tc.kept {
					t.Errorf("fail-safe armed: %v, want %v", got, tc.kept)
				}
				if got := r.attempts(); got != 0 {
					t.Errorf("%d failed attempts counted, want none", got)
				}
				r.fs.ExpireFailSafeArmedOverPASE(t.Context())
			})
		})
	}
}

// unnamedStep is [lastStep] of a host's own handler, which cannot name its
// session.
type unnamedStep struct{ PaseHandler }

// TestUnnamedSessionGoesWithItsWindow: a window closes while the Pake3 of a
// host's own handler is handled. The session that opened during the step is
// closed though the handler does not name it; one that was open before
// stays.
func TestUnnamedSessionGoesWithItsWindow(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newLaterWindow(t)
		openAdmin(t, r.w)
		r.reg.open(0x11)
		r.b.gate.markClosing([]datatype.SessionID{0x11}) // leaves the gate open
		h := &lastStep{id: 0x22, establish: func() error { r.reg.open(0x22); return nil }}
		h.after = func() { r.b.AttachPaseHandlerProvider(nil) }
		r.b.attachSharedPaseHandler(unnamedStep{h})
		beginPase(t, r.b, scKey(1))
		r.pake3(t, 1)
		open := r.reg.Sessions()
		if !h.established || len(open) != 1 || open[0].SessionID != 0x11 {
			t.Fatalf("established %v, sessions open %v; want the one of before alone", h.established, open)
		}
	})
}

// laterWindow is a bridge whose windows are paired one after the other: the
// pairing of the window opened last completes with session id, its fail-safe
// armed.
type laterWindow struct {
	*attemptRig
	reg openSessions
}

func newLaterWindow(t *testing.T) *laterWindow {
	t.Helper()
	r := &laterWindow{newAttemptRig(t, newStartedBridge(t)), openSessions{newSessionListingRegistry()}}
	r.b.AttachSessionRegistry(r.reg)
	t.Cleanup(func() { r.fs.ExpireFailSafeArmedOverPASE(context.Background()) })
	return r
}

// step is the handler of a pairing that establishes id.
func (r *laterWindow) step(id datatype.SessionID) *lastStep {
	return &lastStep{id: id, establish: func() error {
		r.reg.open(id)
		return r.fs.ArmOnPaseSession(context.Background(), id)
	}}
}

// pake3 delivers the last message of the pairing on exchange.
func (r *laterWindow) pake3(t *testing.T, exchange datatype.ExchangeID) {
	t.Helper()
	if err := r.b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodePake3, exchange, false, 0), nil); err != nil {
		t.Errorf("Pake3: %v", err)
	}
}

// pair opens an administrator's window and completes its pairing.
func (r *laterWindow) pair(t *testing.T, id datatype.SessionID, exchange datatype.ExchangeID) {
	t.Helper()
	openAdmin(t, r.w)
	r.b.attachSharedPaseHandler(r.step(id))
	beginPase(t, r.b, scKey(exchange))
	r.pake3(t, exchange)
}

// wantPaired checks that the session id alone is open, with its fail-safe
// and the window open.
func (r *laterWindow) wantPaired(t *testing.T, id datatype.SessionID) {
	t.Helper()
	open := r.reg.Sessions()
	if len(open) != 1 || open[0].SessionID != id || !r.gc.FailSafeArmed() || !r.w.isOpen() {
		t.Errorf("sessions %v, fail-safe %v, window %v; want session %#x with its fail-safe in an open window",
			open, r.gc.FailSafeArmed(), r.w.isOpen(), id)
	}
}

// failingInstaller fails the install of a window's verifier.
type failingInstaller struct{ then func() }

func (f failingInstaller) InstallVerifier(uint64, []byte, uint32, []byte) (restore func(), err error) {
	if f.then != nil {
		f.then()
	}
	return nil, errors.New("malformed verifier")
}

// failOpen opens an administrator's window whose verifier does not install.
func (r *laterWindow) failOpen(t *testing.T) {
	t.Helper()
	if err := r.w.OpenWindow(context.Background(), core.OpenWindowParams{
		CommissioningTimeoutSeconds: 180, Discriminator: 0xABC, PAKEPasscodeVerifier: []byte{1},
	}); err == nil {
		t.Error("a window whose verifier does not install opened")
	}
}

// TestFailedOpenLeavesTheNextWindowsSession: an administrator's open fails
// after its window opened. Another administrator revokes that window, opens
// its own and its commissioner completes a pairing, all of it before the
// failed open first asks for a session to close: that pairing keeps its
// session and its fail-safe.
func TestFailedOpenLeavesTheNextWindowsSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newLaterWindow(t)
		var others int
		other := func() {
			others++
			if others > 1 {
				return
			}
			if err := r.w.RevokeWindow(t.Context()); err != nil {
				t.Error(err)
			}
			r.pair(t, 0x22, 2)
		}
		r.w.setSessionOwner(func(ctx context.Context) {
			other()
			r.b.closePASESessionsOnRevoke(ctx)
		}, func(ctx context.Context, scope PaseSessionScope) {
			other()
			r.b.closePASESessionsOf(ctx, scope)
		})
		r.w.SetPaseVerifierInstaller(failingInstaller{})
		r.failOpen(t)
		if others == 0 {
			t.Fatal("the failed open asked for no session")
		}
		r.wantPaired(t, 0x22)
	})
}

// TestFailedOpenEndsItsOwnPairing: a pairing completed in the window before
// its open failed goes with it, and its fail-safe.
func TestFailedOpenEndsItsOwnPairing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newLaterWindow(t)
		r.w.SetPaseVerifierInstaller(failingInstaller{then: func() {
			r.b.attachSharedPaseHandler(r.step(0x11))
			beginPase(t, r.b, scKey(1))
			r.pake3(t, 1)
		}})
		r.failOpen(t)
		if st := r.w.Snapshot(); len(r.reg.Sessions()) != 0 || r.gc.FailSafeArmed() || st.Open || st.CloseReason != WindowClosedOpenFailed {
			t.Errorf("sessions %v, fail-safe %v, window %+v; want nothing left of the failed open", r.reg.Sessions(), r.gc.FailSafeArmed(), st)
		}
	})
}

// TestFailedOpenBesideTheNextWindow is TestFailedOpenLeavesTheNextWindowsSession
// in whatever order the scheduler gives the two.
func TestFailedOpenBesideTheNextWindow(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newLaterWindow(t)
		done := make(chan struct{})
		r.w.SetPaseVerifierInstaller(failingInstaller{then: func() {
			go func() {
				defer close(done)
				if err := r.w.RevokeWindow(context.Background()); err != nil {
					t.Error(err)
				}
				r.pair(t, 0x22, 2)
			}()
		}})
		r.failOpen(t)
		<-done
		r.wantPaired(t, 0x22)
	})
}

// TestAbortedStepLeavesTheNextWindowsFailSafe: the window of a pairing
// closes while its Pake3 is handled, and the next window's pairing
// completes before that handler establishes its session. The late session
// goes; the fail-safe the other pairing armed stays with its session.
func TestAbortedStepLeavesTheNextWindowsFailSafe(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newLaterWindow(t)
		openAdmin(t, r.w)
		late := r.step(0x11)
		late.before = func() {
			r.w.CloseFor(WindowClosedTimeout)
			r.b.AttachPaseHandlerProvider(nil)
			r.pair(t, 0x22, 2)
		}
		r.b.attachSharedPaseHandler(late)
		beginPase(t, r.b, scKey(1))
		r.pake3(t, 1)
		if !late.established {
			t.Fatal("the late pairing established no session")
		}
		r.wantPaired(t, 0x22)
	})
}

// TestFailedOpenEndsItsPairingBesideTheNextWindows: a window's open fails
// after a pairing completed in it, and the next window's pairing completes
// while the failed one runs its close hooks. The failed window's session
// goes all the same; the next window keeps its own, with its fail-safe.
func TestFailedOpenEndsItsPairingBesideTheNextWindows(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newLaterWindow(t)
		var paired bool
		r.w.OnTransition(func(WindowState) {
			if !paired || r.w.isOpen() {
				return
			}
			paired = false
			// The failed window's session is on its way out, so that the
			// next window takes a pairing.
			r.b.gate.markClosing([]datatype.SessionID{0x11})
			r.pair(t, 0x22, 2)
			r.b.gate.unmarkClosing(0x11)
		})
		r.w.SetPaseVerifierInstaller(failingInstaller{then: func() {
			// No fail-safe armed yet: the next open is not Busy.
			r.b.attachSharedPaseHandler(&lastStep{id: 0x11, establish: func() error {
				r.reg.open(0x11)
				return nil
			}})
			beginPase(t, r.b, scKey(1))
			r.pake3(t, 1)
			paired = true
		}})
		r.failOpen(t)
		r.wantPaired(t, 0x22)
	})
}

// hostSessions is a host's own registry of PASE sessions, each with the
// window that established it, and its PaseSessionCloser.
type hostSessions struct {
	sessions map[datatype.SessionID]uint64
	scopes   []PaseSessionScope
	err      error
	// closing, when set, runs before the sessions are looked at.
	closing func()
}

func (h *hostSessions) ClosePaseSessions(_ context.Context, scope PaseSessionScope) (closed []datatype.SessionID, err error) {
	h.scopes = append(h.scopes, scope)
	if h.closing != nil {
		h.closing()
	}
	for id, window := range h.sessions {
		if scope.Includes(window) {
			delete(h.sessions, id)
			closed = append(closed, id)
		}
	}
	return closed, h.err
}

// TestHostsPaseSessionsOfAFailedOpen: the PASE session a host keeps itself
// goes with the window whose open failed, and the fail-safe it armed ends,
// also when the next window opened before the host was asked: the scope names
// the failed window alone.
func TestHostsPaseSessionsOfAFailedOpen(t *testing.T) {
	t.Parallel()
	for _, next := range []bool{false, true} {
		inBubble(t, func(t *testing.T) {
			r := newLaterWindow(t)
			host := &hostSessions{sessions: map[datatype.SessionID]uint64{}, err: errors.New("one session did not close")}
			r.w.SetPaseSessionCloser(host)
			before := openAdmin(t, r.w)
			host.sessions[0x10] = before
			r.w.CloseFor(WindowClosedTimeout)
			var failed uint64
			var opened bool
			if next {
				r.w.OnTransition(func(WindowState) {
					if failed == 0 || opened || r.w.isOpen() {
						return
					}
					opened = true
					host.sessions[0x22] = openAdmin(t, r.w)
				})
			}
			r.w.SetPaseVerifierInstaller(failingInstaller{then: func() {
				failed = r.w.Snapshot().Generation
				host.sessions[0x11] = failed
				if !next {
					if err := r.fs.ArmOnPaseSession(context.Background(), 0x11); err != nil {
						t.Error(err)
					}
				}
			}})
			r.failOpen(t)
			if want := []PaseSessionScope{{Generation: failed}}; !slices.Equal(host.scopes, want) {
				t.Errorf("next window %v: closes for %+v, want %+v", next, host.scopes, want)
			}
			if _, open := host.sessions[0x11]; open || r.gc.FailSafeArmed() {
				t.Errorf("next window %v: session open %v, fail-safe %v; want nothing left of the failed open", next, open, r.gc.FailSafeArmed())
			}
			if _, open := host.sessions[0x10]; !open {
				t.Errorf("next window %v: the session of the window before was closed", next)
			}
			if _, open := host.sessions[0x22]; open != next {
				t.Errorf("next window %v: its session open %v", next, open)
			}
		})
	}
}

// TestHostsPaseSessionsOfARevoke: a revoke has the host close the sessions of
// the window it closed and of every window before it, ends the fail-safe of
// each, and leaves what the next window established while the host closes.
func TestHostsPaseSessionsOfARevoke(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newLaterWindow(t)
		host := &hostSessions{sessions: map[datatype.SessionID]uint64{}}
		r.w.SetPaseSessionCloser(host)
		host.sessions[0x10] = openAdmin(t, r.w)
		r.w.CloseFor(WindowClosedTimeout)
		revoked := openAdmin(t, r.w)
		host.sessions[0x11] = revoked
		host.closing = func() {
			host.closing = nil
			if r.w.isOpen() {
				t.Error("the host was asked while the window was open")
			}
			host.sessions[0x22] = openAdmin(t, r.w)
			if err := r.fs.ArmOnPaseSession(context.Background(), 0x22); err != nil {
				t.Error(err)
			}
		}
		if err := r.w.RevokeWindow(t.Context()); err != nil {
			t.Fatal(err)
		}
		if want := []PaseSessionScope{{Generation: revoked, Earlier: true}}; !slices.Equal(host.scopes, want) {
			t.Errorf("closes for %+v, want %+v", host.scopes, want)
		}
		if _, open := host.sessions[0x22]; !open || len(host.sessions) != 1 || !r.gc.FailSafeArmed() {
			t.Errorf("sessions %v, fail-safe %v; want session 0x22 alone with its fail-safe", host.sessions, r.gc.FailSafeArmed())
		}
	})
}

// TestHostsPaseSessionsFailSafe: the fail-safe armed over a host's own
// session ends when the host reports it closed.
func TestHostsPaseSessionsFailSafe(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newLaterWindow(t)
		host := &hostSessions{sessions: map[datatype.SessionID]uint64{}}
		host.closing = func() {
			if err := r.fs.ArmOnPaseSession(context.Background(), 0x11); err != nil {
				t.Error(err)
			}
		}
		r.w.SetPaseSessionCloser(host)
		host.sessions[0x11] = openAdmin(t, r.w)
		if err := r.w.RevokeWindow(t.Context()); err != nil {
			t.Fatal(err)
		}
		if r.gc.FailSafeArmed() {
			t.Error("the fail-safe outlived the session that armed it")
		}
	})
}
