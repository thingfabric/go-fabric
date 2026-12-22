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
	"testing"
	"time"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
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
