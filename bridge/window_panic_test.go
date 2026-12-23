// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
)

// openedPanics is an acceptor whose Opened panics.
type openedPanics struct{ testAcceptor }

func (*openedPanics) Opened(uint64) { panic("opened") }

// TestAcceptorThatPanicsInOpenedOpensNoWindow: the open is refused with an
// error, the window's lock is free, and what was open before stays with its
// acceptor.
func TestAcceptorThatPanicsInOpenedOpensNoWindow(t *testing.T) {
	t.Parallel()
	for name, own := range map[string]bool{"no window before": false, "the node's own before": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newUnstartedBridge(t)
			w := NewDisarmedWindowForTest()
			if err := b.AttachCommissioningWindow(w); err != nil {
				t.Fatal(err)
			}
			var next PaseAcceptor = &testAcceptor{handler: noopPaseHandler{}}
			_ = w.SetPaseAcceptorSource(acceptorSource(func(WindowOpening) (PaseAcceptor, error) { return next, nil }))
			if own {
				if err := w.OpenOwnWindow(t.Context(), 0); err != nil {
					t.Fatal(err)
				}
			}
			before := w.Snapshot()
			next = &openedPanics{}
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("the open panics: %v", r)
					}
				}()
				err = w.OpenWindow(t.Context(), core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Kind: core.WindowKindBasic})
			}()
			if err == nil {
				t.Error("the open is reported as done")
			}
			if !w.mu.TryLock() {
				t.Fatal("the window's lock is held after the open")
			}
			w.mu.Unlock()
			if after := w.Snapshot(); after != before || (b.sc.paseHandlerProvider() != nil) != own {
				t.Errorf("window %+v, acceptor attached %v; want %+v, %v", after, b.sc.paseHandlerProvider() != nil, before, own)
			}
		})
	}
}

// TestAcceptorThatPanicsInCloseEndsItsWindow: a window that runs out closes,
// is told and leaves the timer's goroutine alive, whatever its acceptor's
// Close does.
func TestAcceptorThatPanicsInCloseEndsItsWindow(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	w := NewDisarmedWindowForTest()
	if err := b.AttachCommissioningWindow(w); err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	w.SetClock(clk)
	_ = w.SetPaseAcceptorSource(acceptorSource(func(WindowOpening) (PaseAcceptor, error) {
		return &testAcceptor{closed: func() { panic("close") }}, nil
	}))
	if err := w.OpenOwnWindow(t.Context(), time.Minute); err != nil {
		t.Fatal(err)
	}
	told := 0
	w.OnTransition(func(WindowState) { told++ })
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("the expiry panics: %v", r)
			}
		}()
		clk.Advance(time.Minute)
	}()
	if st := w.Snapshot(); st.Open || st.CloseReason != WindowClosedTimeout || told != 1 || b.sc.paseHandlerProvider() != nil {
		t.Errorf("window %+v, told %d times, acceptor attached %v", st, told, b.sc.paseHandlerProvider() != nil)
	}
}

// panickingPaseHandler panics at its first message.
type panickingPaseHandler struct{ acceptingPaseHandler }

func (*panickingPaseHandler) step(paseStage, []byte) (stepResult, error) { panic("handler") }

// TestPaseHandlerThatPanicsEndsItsPairing: a handler that panics ends the
// pairing it was in, which counts as one failed attempt; the slot is free for
// the next one at once. The panic itself goes on to the transport's guard.
func TestPaseHandlerThatPanicsEndsItsPairing(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	key := onExchange(1)
	if b.claimPase(key) != paseClaimTaken {
		t.Fatal("the slot is held")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic is swallowed")
			}
		}()
		_, _ = b.takePaseStep(nil, key, paseAwaitRequest, &panickingPaseHandler{}, nil)
	}()
	if n := b.gate.attempts(); n != 1 {
		t.Errorf("%d failed attempts, want 1", n)
	}
	steps := b.sc.paseStepsRunning()
	if got := b.claimPase(onExchange(2)); got != paseClaimTaken || steps != 0 {
		t.Errorf("the next pairing: claim %v, %d steps left; want it taken, none", got, steps)
	}
	if n := b.gate.attempts(); n != 1 {
		t.Errorf("%d failed attempts after the next claim, want 1", n)
	}
}
