// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/clock/clocktest"
)

// The bridge's lockout and its first doubling (paseLockoutCooldown), and the
// failed attempts that engage it (paseMaxErrors).
const (
	firstLockout  = 15 * time.Minute
	secondLockout = 2 * firstLockout
	attemptCap    = 20
)

// lockoutNode is a started node without a fabric on a fake clock.
func lockoutNode(t *testing.T, change func(*Config)) (*Node, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.New(time.Unix(1_700_000_000, 0))
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSOff{}
	cfg.Clock = fake
	cfg.Logger = slog.New(slog.DiscardHandler)
	if change != nil {
		change(&cfg)
	}
	n := newMDNSTestNode(t, cfg)
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return n, fake
}

// spendAttempts makes failed commissioning attempts until the window closes:
// fail-safes armed in it that end without commissioning.
func spendAttempts(t *testing.T, n *Node) {
	t.Helper()
	for i := range attemptCap {
		if !n.Window().Open {
			t.Fatalf("the window closed after %d failed attempts", i)
		}
		if err := n.root.failSafe.ArmFailSafeFor(t.Context(), 60, 0); err != nil {
			t.Fatal(err)
		}
		n.root.failSafe.ExpireFailSafe(t.Context())
	}
	if st := n.br.CommissioningWindow().Snapshot(); st.Open || st.CloseReason != bridge.WindowClosedFailedAttempts {
		t.Fatalf("after %d failed attempts the window is %+v, want closed by them", attemptCap, st)
	}
}

func wantClosed(t *testing.T, n *Node, when string) {
	t.Helper()
	if w := n.Window(); w.Open {
		t.Fatalf("%s the window is open: %+v", when, w)
	}
}

func wantOwn(t *testing.T, n *Node, timeout time.Duration, when string) {
	t.Helper()
	if w := n.Window(); w.Kind != WindowOwn || w.Timeout != timeout || w.Discriminator != 3840 || w.CommissioningMode != 1 {
		t.Fatalf("%s the window is %+v, want the node's own for %v under its configured discriminator", when, w, timeout)
	}
}

// TestOwnWindowReopensAfterTheLockout: the own window of a node without a
// fabric that too many failed attempts closed opens again when the lockout
// they engaged ends, and not before. That open is no reason to end the
// lockout's growth: the next one lasts twice as long.
func TestOwnWindowReopensAfterTheLockout(t *testing.T) {
	t.Parallel()
	n, fake := lockoutNode(t, nil)
	for _, lockout := range []time.Duration{firstLockout, secondLockout, 2 * secondLockout} {
		spendAttempts(t, n)
		fake.Advance(lockout - time.Nanosecond)
		wantClosed(t, n, "a nanosecond before the lockout ends")
		fake.Advance(time.Nanosecond)
		wantOwn(t, n, bridge.OwnWindowTimeoutUncommissioned, "after a lockout of "+lockout.String())
	}
}

// TestReopenedWindowLastsAsTheClosedOne: the window comes back for the time it
// was opened with, so a window a host opened for three minutes does not become
// one of 48 hours.
func TestReopenedWindowLastsAsTheClosedOne(t *testing.T) {
	t.Parallel()
	n, fake := lockoutNode(t, nil)
	if err := n.OpenOwnWindow(t.Context(), 3*time.Minute); err != nil {
		t.Fatal(err)
	}
	spendAttempts(t, n)
	fake.Advance(firstLockout)
	wantOwn(t, n, 3*time.Minute, "after the lockout")
	fake.Advance(3 * time.Minute)
	wantClosed(t, n, "past its timeout")
}

// TestWindowStaysClosedAfterTheLockout: the window does not come back by
// itself when the host decided otherwise meanwhile.
func TestWindowStaysClosedAfterTheLockout(t *testing.T) {
	t.Parallel()
	blocked := errors.New("blocked by the test")
	for name, tc := range map[string]struct {
		config    func(*Config)
		meanwhile func(ctx context.Context, n *Node) error
	}{
		"the host opened and closed a window": {meanwhile: func(ctx context.Context, n *Node) error {
			return errors.Join(n.OpenOwnWindow(ctx, time.Minute), n.CloseWindow(ctx))
		}},
		"the host closed the window": {meanwhile: func(ctx context.Context, n *Node) error { return n.CloseWindow(ctx) }},
		"the host revoked the window": {meanwhile: func(ctx context.Context, n *Node) error {
			return n.br.CommissioningWindow().RevokeWindow(ctx)
		}},
		"commissioning is blocked": {meanwhile: func(ctx context.Context, n *Node) error {
			n.SetCommissioningBlocked(ctx, blocked)
			return nil
		}},
		"the window is the host's to open": {
			config:    func(cfg *Config) { cfg.Commissioning.WindowOnDemand = true },
			meanwhile: func(context.Context, *Node) error { return nil },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n, fake := lockoutNode(t, tc.config)
			if tc.config != nil {
				if err := n.OpenOwnWindow(t.Context(), 0); err != nil {
					t.Fatal(err)
				}
			}
			spendAttempts(t, n)
			fake.Advance(time.Minute)
			if err := tc.meanwhile(t.Context(), n); err != nil {
				t.Fatal(err)
			}
			fake.Advance(secondLockout)
			wantClosed(t, n, "past the lockout")
		})
	}
}

// TestHostWindowOutlivesTheLockout: a window the host opened during the
// lockout is not replaced by the node's own when the lockout ends.
func TestHostWindowOutlivesTheLockout(t *testing.T) {
	t.Parallel()
	n, fake := lockoutNode(t, nil)
	spendAttempts(t, n)
	if err := n.OpenBasicWindow(t.Context(), WindowCredentials{
		Discriminator: 0x123, Passcode: 20202020, PBKDFIterations: 1000, Salt: stopTestSalt, Timeout: time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	opened := n.Window().Generation
	fake.Advance(secondLockout)
	if w := n.Window(); w.Kind != WindowBasic || w.Generation != opened {
		t.Fatalf("past the lockout the window is %+v, want the host's basic one, generation %d", w, opened)
	}
}

// TestNoWindowAfterTheLockoutOfACommissionedNode: a node with a fabric opens
// no window by itself.
func TestNoWindowAfterTheLockoutOfACommissionedNode(t *testing.T) {
	t.Parallel()
	n, fake, _ := commissionedKeeperNode(t, nil)
	if err := n.OpenOwnWindow(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	spendAttempts(t, n)
	fake.Advance(secondLockout)
	wantClosed(t, n, "past the lockout")
}

// TestReopenWaitsForTheFailSafe: a commissioning still under its fail-safe
// when the lockout ends is let finish; the window comes back once it did not.
func TestReopenWaitsForTheFailSafe(t *testing.T) {
	t.Parallel()
	n, fake := lockoutNode(t, nil)
	spendAttempts(t, n)
	fake.Advance(firstLockout - time.Second)
	if err := n.root.failSafe.ArmFailSafeFor(t.Context(), 60, 0); err != nil {
		t.Fatal(err)
	}
	fake.Advance(10 * time.Second)
	wantClosed(t, n, "under an armed fail-safe")
	n.root.failSafe.ExpireFailSafe(t.Context())
	fake.Advance(reopenPollInterval)
	wantOwn(t, n, bridge.OwnWindowTimeoutUncommissioned, "after the fail-safe ended")
}

// TestStopDuringTheLockout: a stopped node leaves no timer behind that would
// open its window.
func TestStopDuringTheLockout(t *testing.T) {
	t.Parallel()
	n, fake := lockoutNode(t, nil)
	spendAttempts(t, n)
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("armed after Stop: %v", armed)
	}
	fake.Advance(secondLockout)
	wantClosed(t, n, "after Stop")
}

// TestHostOpensAsTheLockoutEnds: a window the host opens at the moment the
// lockout ends is the one that stays, whichever of the two comes first.
func TestHostOpensAsTheLockoutEnds(t *testing.T) {
	t.Parallel()
	for range 5 {
		n, fake := lockoutNode(t, nil)
		spendAttempts(t, n)
		done := make(chan struct{})
		go func() {
			defer close(done)
			fake.Advance(firstLockout)
		}()
		if err := n.OpenBasicWindow(t.Context(), WindowCredentials{
			Discriminator: 0x123, Passcode: 20202020, PBKDFIterations: 1000, Salt: stopTestSalt, Timeout: time.Hour,
		}); err != nil {
			t.Fatal(err)
		}
		<-done
		if w := n.Window(); w.Kind != WindowBasic {
			t.Fatalf("the window is %+v, want the host's basic one", w)
		}
	}
}
