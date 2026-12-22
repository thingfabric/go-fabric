// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"crypto/rand"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// saltGate is crypto/rand's Reader with a gate at the draw of a window's
// PBKDF salt: once armed, the first goroutine that draws one waits there —
// inside the window's transition, which has read the window as open and has
// not attached the PASE acceptor yet.
type saltGate struct {
	io.Reader
	armed   sync.Once
	reached chan struct{}
	release chan struct{}
}

func (g *saltGate) Read(p []byte) (int, error) {
	if len(p) == 32 && inStack("(*windowSalt).renew", false) {
		g.armed.Do(func() {
			close(g.reached)
			<-g.release
		})
	}
	return g.Reader.Read(p)
}

// inStack reports whether the calling goroutine (all false) runs in fn, or
// whether any goroutine waits for a mutex below fn (all true).
func inStack(fn string, all bool) bool {
	buf := make([]byte, 4<<20)
	buf = buf[:runtime.Stack(buf, all)]
	if !all {
		return strings.Contains(string(buf), fn)
	}
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		if strings.Contains(g, "sync.(*Mutex).Lock") && strings.Contains(g, fn) {
			return true
		}
	}
	return false
}

// TestRevokeOvertakesTheOpensTransition: two administrators, each on its
// own CASE session, so their commands run on two goroutines of the device.
// One opens a basic commissioning window; while the device still handles that
// open, the other revokes the window and is answered. From then on the
// device accepts no PASE and advertises no commissionable record: the open's
// handling, resumed after the revoke's, attaches nothing to the closed
// window.
//
// Not parallel: it replaces crypto/rand's Reader.
func TestRevokeOvertakesTheOpensTransition(t *testing.T) {
	ctx := testContext(t)
	dev, a, b := twoFabrics(t, fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.Commissioning.BasicCommissioning = true
	}})
	stranger := a.Controller

	gate := &saltGate{Reader: rand.Reader, reached: make(chan struct{}), release: make(chan struct{})}
	rand.Reader = gate
	defer func() { rand.Reader = gate.Reader }()
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()

	invoke := func(p *fabrictest.Pair, open bool) <-chan error {
		done := make(chan error, 1)
		go func() {
			var err error
			if open {
				_, err = fabrictest.InvokeTimed(ctx, p, 0, admdef.OpenBasicCommissioningWindowRequest{CommissioningTimeout: 180})
			} else {
				_, err = fabrictest.InvokeTimed(ctx, p, 0, admdef.RevokeCommissioningRequest{})
			}
			done <- err
		}()
		return done
	}

	opened := invoke(a, true)
	select {
	case <-gate.reached:
	case err := <-opened:
		t.Fatalf("OpenBasicCommissioningWindow answered (%v) before its transition drew the window's salt", err)
	case <-ctx.Done():
		t.Fatal("the open's transition never drew the window's salt")
	}

	// The revoke either overtakes the open's transition and is answered, or
	// waits for it.
	revoked := invoke(b, false)
	var revokeErr error
	answered := false
	for !answered && !inStack("(*commissioningHost).transition", true) {
		select {
		case revokeErr = <-revoked:
			answered = true
		case <-ctx.Done():
			t.Fatal("the revoke neither ended nor waits for the open's transition")
		default:
			runtime.Gosched()
		}
	}
	release()
	if err := <-opened; err != nil {
		t.Fatalf("OpenBasicCommissioningWindow: %v", err)
	}
	if !answered {
		revokeErr = <-revoked
	}
	if revokeErr != nil {
		t.Fatalf("RevokeCommissioning: %v", revokeErr)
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
// OpenCommissioningWindow replaces the window the node opened itself, and
// while the device still handles that replacement — the window is open, its
// verifier not installed yet — another administrator revokes it and opens
// one of its own. The first administrator's verifier comes too late: the
// open window keeps the acceptor of the administrator that opened it.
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
