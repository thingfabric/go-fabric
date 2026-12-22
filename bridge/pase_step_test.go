// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"
	"testing"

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

func (h *lastStep) establishedSession() (datatype.SessionID, bool) { return h.id, h.established }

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
				r.w.OnTransition(func() {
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
