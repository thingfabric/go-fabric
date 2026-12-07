// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"errors"
	"runtime"
	"testing"
)

// TestRefusedWindowAttachKeepsTheSessionOwner (Fable W7 C6 N1): an attach
// that is refused — the same window after Start, another window, nil —
// never takes the session owner from the window attached already, so a
// revoke of it still closes the PASE sessions through the bridge; the
// refused other window is left without the bridge as its owner.
func TestRefusedWindowAttachKeepsTheSessionOwner(t *testing.T) {
	t.Parallel()
	b, mgr, _ := paseCloseBridge(t)
	w := NewCommissioningWindow(CommissioningWindowConfig{})
	if err := b.AttachCommissioningWindow(w); err != nil {
		t.Fatal(err)
	}
	other := NewCommissioningWindow(CommissioningWindowConfig{})
	if err := b.AttachCommissioningWindow(other); !errors.Is(err, ErrCommissioningWindowAttached) {
		t.Fatalf("another window: %v, want ErrCommissioningWindowAttached", err)
	}
	if err := b.AttachCommissioningWindow(nil); !errors.Is(err, ErrNilCommissioningWindow) {
		t.Fatalf("nil: %v, want ErrNilCommissioningWindow", err)
	}
	// The run claimed: every attach is refused before it touches a window.
	b.startClaim.Store(true)
	if err := b.AttachCommissioningWindow(w); !errors.Is(err, ErrRequiredPortFixed) {
		t.Fatalf("the same window after Start: %v, want ErrRequiredPortFixed", err)
	}
	b.startClaim.Store(false)

	w.mu.RLock()
	owned := w.sessionOwner != nil
	w.mu.RUnlock()
	if !owned {
		t.Fatal("the attached window lost its session owner")
	}
	other.mu.RLock()
	otherOwned := other.sessionOwner != nil
	other.mu.RUnlock()
	if otherOwned {
		t.Fatal("the refused window got the bridge as its session owner")
	}
	if err := w.RevokeWindow(context.Background()); err != nil {
		t.Fatalf("RevokeWindow: %v", err)
	}
	if got := openPASESessions(mgr); got != 0 {
		t.Errorf("PASE sessions after RevokeWindow = %d, want 0", got)
	}
}

// TestAttachThatLosesToTheSameWindowAndStartKeepsItsWiring: N1'. A call
// passes the check before the lock with no window attached; before it
// takes the lock, a concurrent attach of the same window wins and Start
// fixes the ports. The call is refused with ErrRequiredPortFixed, and the
// window — now the attached one — keeps the bridge as its session owner
// and its state-change hook.
//
// The interleaving is deterministic: the test holds the window's read
// lock, so the call blocks in setSessionOwner after its check; TryRLock
// fails once that writer waits, and only then does the test attach the
// window and claim the start.
func TestAttachThatLosesToTheSameWindowAndStartKeepsItsWiring(t *testing.T) {
	t.Parallel()
	b, _, _ := paseCloseBridge(t)
	w := NewCommissioningWindow(CommissioningWindowConfig{})

	w.mu.RLock()
	done := make(chan error, 1)
	go func() { done <- b.AttachCommissioningWindow(w) }()
	for w.mu.TryRLock() {
		w.mu.RUnlock()
		runtime.Gosched()
	}
	// The call waits in setSessionOwner: its check before the lock passed.
	b.mu.Lock()
	b.commissioningWindow = w
	b.attemptWindow.Store(w)
	b.mu.Unlock()
	b.startClaim.Store(true)
	w.mu.RUnlock()

	if err := <-done; !errors.Is(err, ErrRequiredPortFixed) {
		t.Fatalf("attach after the same window won and Start began: %v, want ErrRequiredPortFixed", err)
	}
	w.mu.RLock()
	owned, hooked := w.sessionOwner != nil, w.onStateChanged != nil
	w.mu.RUnlock()
	if !owned || !hooked {
		t.Fatalf("the attached window: session owner %v, state-change hook %v, want both kept", owned, hooked)
	}
}
