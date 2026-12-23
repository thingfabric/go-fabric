// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// TestRevokeOvertakesTheOpensTransition: two administrators, each on its
// own CASE session, so their commands run on two goroutines of the device.
// One opens a basic commissioning window; while the device still handles that
// open, the other revokes the window and is answered. From then on the
// device accepts no PASE and advertises no commissionable record.
func TestRevokeOvertakesTheOpensTransition(t *testing.T) {
	t.Parallel()
	ctx := testContext(t)
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	dev, a, b := twoFabrics(t, fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.Commissioning.BasicCommissioning = true
		cfg.Observers.OnWindowTransition = func(_ context.Context, w node.WindowSnapshot) {
			if w.Kind == node.WindowAdministratorBasic {
				once.Do(func() {
					close(reached)
					<-release
				})
			}
		}
	}})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	stranger := a.Controller

	opened := make(chan error, 1)
	go func() {
		_, err := fabrictest.InvokeTimed(ctx, a, 0, admdef.OpenBasicCommissioningWindowRequest{CommissioningTimeout: 180})
		opened <- err
	}()
	select {
	case <-reached:
	case err := <-opened:
		t.Fatalf("OpenBasicCommissioningWindow answered (%v) before its transition was handled", err)
	case <-ctx.Done():
		t.Fatal("the open was never told")
	}
	if _, err := fabrictest.InvokeTimed(ctx, b, 0, admdef.RevokeCommissioningRequest{}); err != nil {
		t.Fatalf("RevokeCommissioning: %v", err)
	}
	resume()
	if err := <-opened; err != nil {
		t.Fatalf("OpenBasicCommissioningWindow: %v", err)
	}

	if w := dev.Node().Window(); w.Open || w.CommissioningMode != 0 {
		t.Errorf("window after the revoke: open %v, advertised CM=%d; want closed and no record", w.Open, w.CommissioningMode)
	}
	attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := stranger.PASE(attempt, dev); err == nil {
		t.Error("a PASE session was established with the setup passcode after RevokeCommissioning was answered")
	}
}

// verifierFor is an administrator's OpenCommissioningWindow for passcode.
func verifierFor(t *testing.T, passcode uint32) admdef.OpenCommissioningWindowRequest {
	t.Helper()
	salt := []byte("window race salt")
	vc, err := spake2.NewVerifierContext(passcode, salt, spake2.IterationsMin)
	if err != nil {
		t.Fatal(err)
	}
	l, err := vc.L.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return admdef.OpenCommissioningWindowRequest{
		CommissioningTimeout: 180, Discriminator: 0xF00, Iterations: spake2.IterationsMin, Salt: salt,
		PakePasscodeVerifier: append(vc.W0.FillBytes(make([]byte, spake2.VerifierW0Size)), l...),
	}
}

// TestLateVerifierLeavesTheOtherAdministratorsWindow: an administrator's
// OpenCommissioningWindow replaces the node's own window, and
// while the device still handles that replacement another administrator
// revokes the window and opens one of its own. That one keeps the acceptor of
// the administrator that opened it.
func TestLateVerifierLeavesTheOtherAdministratorsWindow(t *testing.T) {
	t.Parallel()
	ctx := testContext(t)
	var armed atomic.Bool
	reached, release := make(chan struct{}), make(chan struct{})
	dev, a, b := twoFabrics(t, fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.Observers.OnWindowTransition = func(context.Context, node.WindowSnapshot) {
			if armed.CompareAndSwap(true, false) {
				close(reached)
				<-release
			}
		}
	}})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	if err := dev.Node().OpenOwnWindow(ctx, 0); err != nil {
		t.Fatal(err)
	}

	armed.Store(true)
	opened := make(chan error, 1)
	go func() {
		_, err := fabrictest.InvokeTimed(ctx, a, 0, verifierFor(t, dev.Passcode()+1))
		opened <- err
	}()
	select {
	case <-reached:
	case err := <-opened:
		t.Fatalf("the first administrator's open answered (%v) before it handled the replacement", err)
	case <-ctx.Done():
		t.Fatal("the first administrator's open never replaced the node's own window")
	}
	if _, err := fabrictest.InvokeTimed(ctx, b, 0, admdef.RevokeCommissioningRequest{}); err != nil {
		t.Fatalf("RevokeCommissioning: %v", err)
	}
	if _, err := fabrictest.InvokeTimed(ctx, b, 0, verifierFor(t, dev.Passcode())); err != nil {
		t.Fatalf("the second administrator's open: %v", err)
	}
	resume()
	if err := <-opened; err != nil {
		t.Fatalf("the first administrator's open: %v", err)
	}

	if w := dev.Node().Window(); !w.Open || w.Kind != node.WindowEnhanced {
		t.Fatalf("window %+v, want the second administrator's open", w)
	}
	attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := a.Controller.PASE(attempt, dev); err != nil {
		t.Errorf("PASE with the passcode of the open window: %v", err)
	}
}
