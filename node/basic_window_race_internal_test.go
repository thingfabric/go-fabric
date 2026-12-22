// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// attachedPase is the PASE acceptor attached to the bridge, with the
// configured one to compare it with.
func (h *commissioningHost) attachedPase() (attached, baseline *bridge.PerExchangePaseProvider) {
	h.installMu.Lock()
	defer h.installMu.Unlock()
	return h.acceptor, h.baseline
}

// windowCreds are credentials of a basic window.
func windowCreds(t *testing.T) WindowCredentials {
	t.Helper()
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		t.Fatal(err)
	}
	return WindowCredentials{Passcode: 34567890, Discriminator: 0x123, PBKDFIterations: 1000, Salt: salt}
}

// TestRefusedBasicWindowLeavesTheAdministratorsAcceptor (review II,
// R2-P6-conc-2413, R3-conc-3751): a basic window's acceptor is attached by
// the transition of the window it opened, so a basic window refused while
// an administrator's is open (ErrAdministratorWindowOpen) never touches
// that window's acceptor: the administrator's verifier, or the configured
// passcode of its basic window.
func TestRefusedBasicWindowLeavesTheAdministratorsAcceptor(t *testing.T) {
	t.Parallel()
	for name, params := range map[string]core.OpenWindowParams{
		"enhanced": {CommissioningTimeoutSeconds: 180, Discriminator: 100, PAKEPasscodeVerifier: testVerifier(t), Iterations: 1000, Salt: stopTestSalt},
		"basic":    {CommissioningTimeoutSeconds: 180, IsBasicWindow: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
			ctx := t.Context()
			if err := n.br.CommissioningWindow().OpenWindow(ctx, params); err != nil {
				t.Fatalf("administrator OpenWindow: %v", err)
			}
			before, baseline := n.window.attachedPase()
			if before == nil || (before == baseline) != params.IsBasicWindow {
				t.Fatalf("the administrator's window: acceptor %p, configured %p", before, baseline)
			}
			if err := n.OpenBasicWindow(ctx, windowCreds(t)); !errors.Is(err, bridge.ErrAdministratorWindowOpen) {
				t.Fatalf("OpenBasicWindow = %v, want ErrAdministratorWindowOpen", err)
			}
			if after, _ := n.window.attachedPase(); after != before {
				t.Errorf("the refused basic window changed the acceptor from %p to %p", before, after)
			}
			if len(n.window.opening) != 0 {
				t.Errorf("%d acceptors left of the refused open", len(n.window.opening))
			}
		})
	}
}

// beforeInstall runs first ahead of the node's installer at the next
// verifier handed over — between the window's open and the install — and
// then after, and reports the calls of both.
func beforeInstall(n *Node, first, then func()) (ran *bool) {
	ran = new(bool)
	n.br.CommissioningWindow().SetPaseVerifierInstaller(&aroundInstall{PaseVerifierInstaller: n.window, first: first, then: then, ran: ran})
	return ran
}

// aroundInstall is an installer that runs first and then around its first
// call.
type aroundInstall struct {
	bridge.PaseVerifierInstaller
	first, then func()
	ran         *bool
}

func (a *aroundInstall) InstallVerifier(generation uint64, verifier []byte, iterations uint32, salt []byte) (func(), error) {
	if *a.ran {
		return a.PaseVerifierInstaller.InstallVerifier(generation, verifier, iterations, salt)
	}
	*a.ran = true
	a.first()
	restore, err := a.PaseVerifierInstaller.InstallVerifier(generation, verifier, iterations, salt)
	a.then()
	return restore, err
}

// enhanced is an administrator's window with verifier.
func enhanced(verifier []byte) core.OpenWindowParams {
	return core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Discriminator: 100, PAKEPasscodeVerifier: verifier, Iterations: 1000, Salt: stopTestSalt}
}

// TestVerifierOfAClosedWindowIsNotInstalled: an administrator's window
// closed between its open and the install of its verifier gets no
// acceptor, not even until the open's own check.
func TestVerifierOfAClosedWindowIsNotInstalled(t *testing.T) {
	t.Parallel()
	n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
	w := n.br.CommissioningWindow()
	installed := beforeInstall(n, func() { w.CloseFor(bridge.WindowClosedRevoked) }, func() {
		if p, _ := n.window.attachedPase(); p != nil {
			t.Error("the verifier of a closed window was attached")
		}
	})
	if err := w.OpenWindow(t.Context(), enhanced(testVerifier(t))); err != nil {
		t.Fatalf("OpenWindow: %v", err)
	}
	if !*installed {
		t.Fatal("the verifier was never handed over")
	}
	if p, _ := n.window.attachedPase(); p != nil || n.Window().Open {
		t.Errorf("after the open: acceptor %p, window open %v", p, n.Window().Open)
	}
}

// TestVerifierOfAReplacedWindowIsNotInstalled: an administrator's window
// ends between its open and the install of its verifier, and another window
// is open by then. That one keeps its acceptor and stays open, whether the
// late verifier is well formed or not, and whether the other window is an
// administrator's or the node's own.
func TestVerifierOfAReplacedWindowIsNotInstalled(t *testing.T) {
	t.Parallel()
	good := testVerifier(t)
	offCurve := append([]byte(nil), good...)
	offCurve[len(offCurve)-1] ^= 1
	others := map[string]func(ctx context.Context, n *Node) error{
		"enhanced": func(ctx context.Context, n *Node) error {
			return n.br.CommissioningWindow().OpenWindow(ctx, enhanced(good))
		},
		"administrator's basic": func(ctx context.Context, n *Node) error {
			return n.br.CommissioningWindow().OpenWindow(ctx, core.OpenWindowParams{CommissioningTimeoutSeconds: 180, IsBasicWindow: true})
		},
		"own":        func(ctx context.Context, n *Node) error { return n.OpenOwnWindow(ctx, 0) },
		"node basic": func(ctx context.Context, n *Node) error { return n.OpenBasicWindow(ctx, windowCreds(t)) },
	}
	for name, open := range others {
		for kind, late := range map[string][]byte{"valid": good, "off the curve": offCurve} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
				ctx, w := t.Context(), n.br.CommissioningWindow()
				var want *bridge.PerExchangePaseProvider
				var generation uint64
				beforeInstall(n, func() {
					if err := w.RevokeWindow(ctx); err != nil {
						t.Errorf("RevokeWindow: %v", err)
					}
					if err := open(ctx, n); err != nil {
						t.Errorf("the other window: %v", err)
					}
					want, _ = n.window.attachedPase()
					generation = w.Snapshot().Generation
				}, func() {
					if p, _ := n.window.attachedPase(); p != want {
						t.Error("the late verifier changed the acceptor of the open window")
					}
				})
				if err := w.OpenWindow(ctx, enhanced(late)); (err != nil) != (kind != "valid") {
					t.Fatalf("OpenWindow: %v", err)
				}
				if p, _ := n.window.attachedPase(); p == nil || p != want {
					t.Errorf("acceptor %p after the late open, want the open window's %p", p, want)
				}
				if st := w.Snapshot(); !st.Open || st.Generation != generation {
					t.Errorf("window %+v, want the other one, %d, still open", st, generation)
				}
			})
		}
	}
}

// TestOverlappingWindowTransitions opens and closes the window from
// several goroutines — the node's own, basic ones, administrators' — and
// asserts after every close of a round that nothing is left: no acceptor,
// no record.
func TestOverlappingWindowTransitions(t *testing.T) {
	t.Parallel()
	n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
	ctx, w := t.Context(), n.br.CommissioningWindow()
	creds, verifier := windowCreds(t), testVerifier(t)
	actions := []func(){
		func() { _ = n.OpenOwnWindow(ctx, 0) },
		func() { _ = n.OpenBasicWindow(ctx, creds) },
		func() {
			_ = w.OpenWindow(ctx, core.OpenWindowParams{CommissioningTimeoutSeconds: 180, IsBasicWindow: true})
		},
		func() {
			_ = w.OpenWindow(ctx, core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Discriminator: 100, PAKEPasscodeVerifier: verifier, Iterations: 1000, Salt: stopTestSalt})
		},
		func() { _ = w.RevokeWindow(ctx) },
		func() { w.CloseFor(bridge.WindowClosedByHost) },
	}
	for round := range 50 {
		var wg sync.WaitGroup
		for _, act := range actions {
			wg.Go(act)
		}
		wg.Wait()
		w.CloseFor(bridge.WindowClosedByHost)
		if p, _ := n.window.attachedPase(); p != nil {
			t.Fatalf("round %d: an acceptor is attached to the closed window", round)
		}
		if s := n.Window(); s.Open || s.CommissioningMode != 0 {
			t.Fatalf("round %d: window %+v, want closed and not advertised", round, s)
		}
		n.window.installMu.Lock()
		active, opening := n.window.active, len(n.window.opening)
		n.window.installMu.Unlock()
		if active != nil || opening != 0 {
			t.Fatalf("round %d: window acceptor %p, %d opening", round, active, opening)
		}
	}
}

// hookAdvertiser runs publish in each commissionable publish.
type hookAdvertiser struct {
	*mdns.Noop
	publish func()
}

func (a *hookAdvertiser) Publish(ctx context.Context, svc mdns.Service) error {
	if svc.ServiceType == mdns.ServiceTypeCommissionable && a.publish != nil {
		a.publish()
	}
	return a.Noop.Publish(ctx, svc)
}

// TestWindowClosedWhileItsRecordIsPublished: a host that closes the window
// from inside the publish of its record gets its call back, with no
// acceptor attached, and the record is withdrawn once the publish is
// through.
func TestWindowClosedWhileItsRecordIsPublished(t *testing.T) {
	t.Parallel()
	adv := &hookAdvertiser{Noop: mdns.NewNoop()}
	n, _, _ := commissionedKeeperNode(t, adv)
	ctx := t.Context()
	published := 0
	adv.publish = func() {
		published++
		if err := n.CloseWindow(ctx); err != nil {
			t.Errorf("CloseWindow: %v", err)
		}
		if p, _ := n.window.attachedPase(); p != nil {
			t.Error("an acceptor is attached after CloseWindow returned")
		}
	}
	if err := n.OpenOwnWindow(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if published != 1 {
		t.Errorf("%d publishes, want one", published)
	}
	if s := n.Window(); s.Open || s.CommissioningMode != 0 {
		t.Errorf("window %+v, want closed and not advertised", s)
	}
}

// testVerifier is an administrator's PASE verifier.
func testVerifier(t *testing.T) []byte {
	t.Helper()
	vc, err := spake2.NewVerifierContext(20202020, stopTestSalt, 1000)
	if err != nil {
		t.Fatal(err)
	}
	l, err := vc.L.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return append(vc.W0.FillBytes(make([]byte, spake2.VerifierW0Size)), l...)
}
