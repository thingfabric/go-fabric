// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"

	"thingfabric.dev/go-fabric/bridge"
)

// ─── fakeEphemeralProvider ────────────────────────────────────────────────────

type fakeEphemeralProvider struct {
	creds bridge.EphemeralCredentials
	err   error
	calls atomic.Int32
	// installErr is what each install answers.
	installErr error
	// installs and restores count the acceptors installed and taken away;
	// generation is the window the last install was told.
	installs, restores atomic.Int32
	generation         atomic.Uint64
}

func (f *fakeEphemeralProvider) Generate(context.Context) (bridge.EphemeralCredentials, error) {
	f.calls.Add(1)
	if f.err != nil {
		return bridge.EphemeralCredentials{}, f.err
	}
	creds := f.creds
	creds.Install = func(generation uint64) (func(), error) {
		f.installs.Add(1)
		f.generation.Store(generation)
		if f.installErr != nil {
			return nil, f.installErr
		}
		return func() { f.restores.Add(1) }, nil
	}
	return creds, nil
}

// ─── RandomDiscriminator ─────────────────────────────────────────────────────

func TestRandomDiscriminator_HighBitsClear(t *testing.T) {
	t.Parallel()
	for i := range 100 {
		d, err := bridge.RandomDiscriminator()
		if err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
		if d > 0x0FFF {
			t.Errorf("iteration %d: discriminator 0x%X exceeds 12-bit range (0x0FFF)", i, d)
		}
	}
}

// ─── RandomPasscode ───────────────────────────────────────────────────────────

func TestRandomPasscode_RangeAndInvalidSet(t *testing.T) {
	t.Parallel()
	invalid := map[uint32]struct{}{
		0:        {},
		11111111: {},
		22222222: {},
		33333333: {},
		44444444: {},
		55555555: {},
		66666666: {},
		77777777: {},
		88888888: {},
		99999999: {},
		12345678: {},
		87654321: {},
	}
	for i := range 200 {
		p, err := bridge.RandomPasscode()
		if err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
		if p > 99999998 {
			t.Errorf("iteration %d: passcode %d exceeds 99999998", i, p)
		}
		if _, bad := invalid[p]; bad {
			t.Errorf("iteration %d: passcode %d is in the invalid set", i, p)
		}
	}
}

// ─── RandomSalt ───────────────────────────────────────────────────────────────

func TestRandomSalt_Length(t *testing.T) {
	t.Parallel()
	s1, err := bridge.RandomSalt()
	if err != nil {
		t.Fatalf("first RandomSalt: unexpected error: %v", err)
	}
	if len(s1) != 32 {
		t.Errorf("len(salt) = %d, want 32", len(s1))
	}

	s2, err := bridge.RandomSalt()
	if err != nil {
		t.Fatalf("second RandomSalt: unexpected error: %v", err)
	}
	if bytes.Equal(s1, s2) {
		t.Error("two RandomSalt calls returned identical values (probability 1/2^128 — almost certainly a bug)")
	}
}

// ─── CommissioningWindowOpener ephemeral mode ─────────────────────────────────

func TestCommissioningWindowOpener_Ephemeral_UsesProviderCreds(t *testing.T) {
	t.Parallel()
	const (
		disc     uint16 = 0x123
		passcode uint32 = 20202022
	)
	w := bridge.NewDisarmedWindowForTest()
	opener := bridge.NewCommissioningWindowOpener(w, 0xABC, 0, 0x1234, 0x5678)

	fake := &fakeEphemeralProvider{
		creds: bridge.EphemeralCredentials{
			Discriminator: disc,
			Passcode:      passcode,
		},
	}
	opener.SetEphemeralProvider(fake)

	result, err := opener.OpenCommissioningWindow(context.Background(), 600)
	if err != nil {
		t.Fatalf("OpenCommissioningWindow: unexpected error: %v", err)
	}

	if result.Discriminator != disc {
		t.Errorf("Discriminator = 0x%X, want 0x%X", result.Discriminator, disc)
	}
	if result.Passcode != passcode {
		t.Errorf("Passcode = %d, want %d", result.Passcode, passcode)
	}
	if len(result.ManualCode) != 11 {
		t.Errorf("ManualCode = %q (len=%d), want 11 chars", result.ManualCode, len(result.ManualCode))
	}
	if !strings.HasPrefix(result.QRCode, "MT:") {
		t.Errorf("QRCode = %q, want prefix \"MT:\"", result.QRCode)
	}
}

func TestCommissioningWindowOpener_Ephemeral_RestoreCalledOnRevoke(t *testing.T) {
	t.Parallel()
	w := bridge.NewDisarmedWindowForTest()
	opener := bridge.NewCommissioningWindowOpener(w, 0xABC, 0, 0x1234, 0x5678)

	fake := &fakeEphemeralProvider{
		creds: bridge.EphemeralCredentials{
			Discriminator: 0x456,
			Passcode:      20202021,
		},
	}
	opener.SetEphemeralProvider(fake)

	if _, err := opener.OpenCommissioningWindow(context.Background(), 600); err != nil {
		t.Fatalf("OpenCommissioningWindow: unexpected error: %v", err)
	}

	if err := w.RevokeWindow(context.Background()); err != nil {
		t.Fatalf("RevokeWindow: unexpected error: %v", err)
	}
	if n := fake.restores.Load(); n != 1 {
		t.Errorf("restore call count after RevokeWindow = %d, want 1", n)
	}

	// A second RevokeWindow must not re-fire restore (closure is nilled on close).
	if err := w.RevokeWindow(context.Background()); err != nil {
		t.Fatalf("second RevokeWindow: unexpected error: %v", err)
	}
	if n := fake.restores.Load(); n != 1 {
		t.Errorf("restore call count after second RevokeWindow = %d, want still 1", n)
	}
}

func TestCommissioningWindowOpener_Ephemeral_ProviderErrorNoSwap(t *testing.T) {
	t.Parallel()
	providerErr := errors.New("spake2+ gen failed")

	w := bridge.NewDisarmedWindowForTest()
	opener := bridge.NewCommissioningWindowOpener(w, 0xABC, 99999997, 0x1234, 0x5678)

	fake := &fakeEphemeralProvider{
		err: providerErr,
	}
	opener.SetEphemeralProvider(fake)

	_, err := opener.OpenCommissioningWindow(context.Background(), 600)
	if err == nil {
		t.Fatal("OpenCommissioningWindow: expected error, got nil")
	}
	if !errors.Is(err, providerErr) {
		t.Errorf("error = %v; want it to wrap %v", err, providerErr)
	}

	snap := w.CurrentWindow(context.Background())
	if snap.Status != admdef.CommissioningWindowStatusWindowNotOpen {
		t.Errorf("window status = %v after provider error, want Closed", snap.Status)
	}

	if n := fake.restores.Load(); n != 0 {
		t.Errorf("restore call count = %d, want 0 (provider errored, no swap happened)", n)
	}
	if n := fake.calls.Load(); n != 1 {
		t.Errorf("provider call count = %d, want 1", n)
	}
}

func TestCommissioningWindowOpener_Ephemeral_PasscodeZeroFromProvider(t *testing.T) {
	t.Parallel()
	w := bridge.NewDisarmedWindowForTest()
	opener := bridge.NewCommissioningWindowOpener(w, 0xABC, 0, 0x1234, 0x5678)

	fake := &fakeEphemeralProvider{
		creds: bridge.EphemeralCredentials{
			Discriminator: 0x789,
			Passcode:      0, // invalid
		},
	}
	opener.SetEphemeralProvider(fake)

	_, err := opener.OpenCommissioningWindow(context.Background(), 600)
	if !errors.Is(err, bridge.ErrCommissioningWindowNotConfigured) {
		t.Errorf("want ErrCommissioningWindowNotConfigured, got %v", err)
	}

	if n := fake.installs.Load(); n != 0 {
		t.Errorf("%d acceptors installed for a window that never opened, want 0", n)
	}
}

// TestCommissioningWindowOpener_SetEphemeralProvider_Nil verifies that
// SetEphemeralProvider(nil) clears the provider and subsequent calls to
// OpenCommissioningWindow use the opener's static passcode instead.
func TestCommissioningWindowOpener_SetEphemeralProvider_Nil(t *testing.T) {
	t.Parallel()
	const passcode uint32 = 20202021

	w := bridge.NewDisarmedWindowForTest()
	opener := bridge.NewCommissioningWindowOpener(w, 0xABC, passcode, 0x1234, 0x5678)

	// Install an ephemeral provider, then clear it.
	fake := &fakeEphemeralProvider{
		creds: bridge.EphemeralCredentials{
			Discriminator: 0x111,
			Passcode:      11111111, // would be invalid — we never expect it to be used
		},
	}
	opener.SetEphemeralProvider(fake)
	opener.SetEphemeralProvider(nil) // clear

	// Without an ephemeral provider the opener uses the static passcode.
	result, err := opener.OpenCommissioningWindow(context.Background(), 600)
	if err != nil {
		t.Fatalf("OpenCommissioningWindow after SetEphemeralProvider(nil): unexpected error: %v", err)
	}
	if result.Passcode != passcode {
		t.Errorf("Passcode = %d, want %d (static passcode)", result.Passcode, passcode)
	}
	// The fake provider must not have been called after it was cleared.
	if n := fake.calls.Load(); n != 0 {
		t.Errorf("fakeEphemeralProvider call count = %d, want 0 (provider was cleared)", n)
	}
}

// TestCommissioningWindowOpener_Ephemeral_RefusedOpenInstallsNothing: an open
// refused because an administrator's window is open answers
// ErrCommissioningWindowAlreadyOpen and leaves that window's acceptor
// installed.
func TestCommissioningWindowOpener_Ephemeral_RefusedOpenInstallsNothing(t *testing.T) {
	t.Parallel()
	w := bridge.NewDisarmedWindowForTest()
	opener := bridge.NewCommissioningWindowOpener(w, 0xABC, 0, 0x1234, 0x5678)
	fake := &fakeEphemeralProvider{creds: bridge.EphemeralCredentials{Discriminator: 0x456, Passcode: 20202021}}
	opener.SetEphemeralProvider(fake)
	if _, err := opener.OpenCommissioningWindow(context.Background(), 600); err != nil {
		t.Fatalf("first OpenCommissioningWindow: unexpected error: %v", err)
	}
	_, err := opener.OpenCommissioningWindow(context.Background(), 600)
	if !errors.Is(err, bridge.ErrCommissioningWindowAlreadyOpen) {
		t.Errorf("second OpenCommissioningWindow: want ErrCommissioningWindowAlreadyOpen, got %v", err)
	}
	if i, r := fake.installs.Load(), fake.restores.Load(); i != 1 || r != 0 {
		t.Errorf("%d installs and %d restores after the refused open, want the first window's install alone", i, r)
	}
}

// TestCommissioningWindowOpener_Ephemeral_InstallIsToldItsWindow: the install
// runs with the window open and is told its generation, one more per window; a
// failed install closes the window and its error reaches the caller.
func TestCommissioningWindowOpener_Ephemeral_InstallIsToldItsWindow(t *testing.T) {
	t.Parallel()
	w := bridge.NewDisarmedWindowForTest()
	opener := bridge.NewCommissioningWindowOpener(w, 0xABC, 0, 0x1234, 0x5678)
	fake := &fakeEphemeralProvider{creds: bridge.EphemeralCredentials{Discriminator: 0x456, Passcode: 20202021}}
	opener.SetEphemeralProvider(fake)
	for range 2 {
		if _, err := opener.OpenCommissioningWindow(context.Background(), 600); err != nil {
			t.Fatal(err)
		}
		if st := w.Snapshot(); !st.Open || st.Generation != fake.generation.Load() || st.Discriminator != 0x456 {
			t.Fatalf("window %+v, installed for generation %d", st, fake.generation.Load())
		}
		if err := w.RevokeWindow(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := fake.generation.Load(); got != 2 {
		t.Errorf("the second window's install was told generation %d, want 2", got)
	}
	fake.installErr = errors.New("no acceptor")
	if _, err := opener.OpenCommissioningWindow(context.Background(), 600); !errors.Is(err, fake.installErr) {
		t.Fatalf("OpenCommissioningWindow = %v, want the install's error", err)
	}
	if st := w.Snapshot(); st.Open || st.CloseReason != bridge.WindowClosedOpenFailed {
		t.Errorf("window %+v after a failed install, want it closed as open-failed", st)
	}
}

// TestCommissioningWindowOpener_Ephemeral_NeedsAnInstall: credentials nobody
// can install open no window.
func TestCommissioningWindowOpener_Ephemeral_NeedsAnInstall(t *testing.T) {
	t.Parallel()
	w := bridge.NewDisarmedWindowForTest()
	opener := bridge.NewCommissioningWindowOpener(w, 0xABC, 0, 0x1234, 0x5678)
	opener.SetEphemeralProvider(noInstall{})
	if _, err := opener.OpenCommissioningWindow(context.Background(), 600); !errors.Is(err, bridge.ErrCommissioningWindowNotConfigured) || w.Snapshot().Open {
		t.Fatalf("OpenCommissioningWindow = %v, open %v; want ErrCommissioningWindowNotConfigured and no window", err, w.Snapshot().Open)
	}
}

type noInstall struct{}

func (noInstall) Generate(context.Context) (bridge.EphemeralCredentials, error) {
	return bridge.EphemeralCredentials{Discriminator: 0x456, Passcode: 20202021}, nil
}

// TestCommissioningWindow_TransitionNamesItsWindow: each callback is handed
// the state its own transition left, with the generation of its window — what
// a host that attaches the configured acceptor for an own or a basic window
// records — also when a callback before it already closed the window.
func TestCommissioningWindow_TransitionNamesItsWindow(t *testing.T) {
	t.Parallel()
	w := bridge.NewDisarmedWindowForTest()
	w.OnTransition(func(st bridge.WindowState) {
		if st.Open && st.Generation == 2 {
			w.CloseFor(bridge.WindowClosedByHost)
		}
	})
	type seen struct {
		open       bool
		generation uint64
	}
	var got []seen
	w.OnTransition(func(st bridge.WindowState) { got = append(got, seen{st.Open, st.Generation}) })
	if err := w.OpenOwnWindow(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if err := w.OpenWindow(t.Context(), core.OpenWindowParams{CommissioningTimeoutSeconds: 600, IsBasicWindow: true}); err != nil {
		t.Fatal(err)
	}
	want := []seen{{true, 1}, {false, 1}, {false, 2}, {true, 2}}
	if !slices.Equal(got, want) {
		t.Fatalf("transitions %v, want %v", got, want)
	}
}
