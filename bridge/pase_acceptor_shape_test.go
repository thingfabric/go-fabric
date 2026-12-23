// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
)

// TestABridgeHasOnePaseAcceptor: the PASE acceptor is the window's or the
// host's standing one. Whichever is there first, the other is refused and
// changes nothing, on every way to either.
func TestABridgeHasOnePaseAcceptor(t *testing.T) {
	t.Parallel()
	standing := func(HandshakeKey) PaseHandler { return noopPaseHandler{} }
	newWindow := func(t *testing.T, b *Bridge) *CommissioningWindow {
		t.Helper()
		w := NewDisarmedWindowForTest()
		if err := b.AttachCommissioningWindow(w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	t.Run("the window has a source", func(t *testing.T) {
		t.Parallel()
		b := newUnstartedBridge(t)
		w := newWindow(t, b)
		if err := w.SetPaseAcceptorSource(acceptorSource(accepting)); err != nil {
			t.Fatal(err)
		}
		for _, open := range []bool{false, true} {
			if open {
				if err := w.OpenOwnWindow(t.Context(), 0); err != nil {
					t.Fatal(err)
				}
			}
			for name, p := range map[string]PaseHandlerProvider{"attach": standing, "detach": nil} {
				if err := b.AttachPaseHandlerProvider(p); !errors.Is(err, ErrWindowPaseAcceptor) {
					t.Errorf("%s with the window open %v: %v, want ErrWindowPaseAcceptor", name, open, err)
				}
				if attached := b.sc.paseHandlerProvider() != nil; attached != open {
					t.Errorf("after the refused %s: an acceptor attached %v, want %v", name, attached, open)
				}
			}
		}
	})
	t.Run("the window is open on an acceptor it was given", func(t *testing.T) {
		t.Parallel()
		b := newUnstartedBridge(t)
		w := newWindow(t, b)
		if err := w.OpenOwnWindowWith(t.Context(), 0, &testAcceptor{}); err != nil {
			t.Fatal(err)
		}
		if err := b.AttachPaseHandlerProvider(standing); !errors.Is(err, ErrWindowPaseAcceptor) {
			t.Errorf("attach: %v, want ErrWindowPaseAcceptor", err)
		}
		w.CloseFor(WindowClosedByHost)
		if err := b.AttachPaseHandlerProvider(standing); err != nil {
			t.Errorf("attach after the window: %v", err)
		}
	})
	t.Run("a standing acceptor is attached", func(t *testing.T) {
		t.Parallel()
		b := newUnstartedBridge(t)
		w := newWindow(t, b)
		if err := b.AttachPaseHandlerProvider(standing); err != nil {
			t.Fatal(err)
		}
		if err := w.SetPaseAcceptorSource(acceptorSource(accepting)); !errors.Is(err, ErrStandingPaseAcceptor) {
			t.Errorf("the source: %v, want ErrStandingPaseAcceptor", err)
		}
		if err := w.OpenOwnWindowWith(t.Context(), 0, &testAcceptor{}); !errors.Is(err, ErrStandingPaseAcceptor) || w.isOpen() {
			t.Errorf("a window with an acceptor: %v, open %v; want ErrStandingPaseAcceptor, closed", err, w.isOpen())
		}
		// The window by itself opens and closes beside it, and leaves it.
		if err := w.OpenWindow(t.Context(), core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Kind: core.WindowKindBasic}); err != nil {
			t.Fatal(err)
		}
		w.CloseFor(WindowClosedByHost)
		if b.sc.paseHandlerProvider() == nil {
			t.Error("the window's close detached the standing acceptor")
		}
		if err := b.AttachPaseHandlerProvider(nil); err != nil {
			t.Fatal(err)
		}
		if err := w.SetPaseAcceptorSource(acceptorSource(accepting)); err != nil {
			t.Errorf("the source once the standing acceptor is gone: %v", err)
		}
	})
	t.Run("a window with a source comes to a standing acceptor", func(t *testing.T) {
		t.Parallel()
		b := newUnstartedBridge(t)
		if err := b.AttachPaseHandlerProvider(standing); err != nil {
			t.Fatal(err)
		}
		w := NewDisarmedWindowForTest()
		if err := w.SetPaseAcceptorSource(acceptorSource(accepting)); err != nil {
			t.Fatal(err)
		}
		if err := b.AttachCommissioningWindow(w); !errors.Is(err, ErrStandingPaseAcceptor) || b.CommissioningWindow() != nil {
			t.Errorf("the window: %v, attached %v; want ErrStandingPaseAcceptor, none", err, b.CommissioningWindow() != nil)
		}
	})
}
