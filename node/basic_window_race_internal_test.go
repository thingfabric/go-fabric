// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// keptAcceptors records what a window does with the acceptors of the node's
// source: which window each was opened for, and that it was closed.
type keptAcceptors struct {
	bridge.PaseAcceptorSource
	mu   sync.Mutex
	made []*keptAcceptor
	// asked runs before the node's source is asked.
	asked func()
}

type keptAcceptor struct {
	bridge.PaseAcceptor
	opened, closed atomic.Bool
}

func (a *keptAcceptor) Opened(generation uint64) {
	a.opened.Store(true)
	a.PaseAcceptor.Opened(generation)
}

func (a *keptAcceptor) Close() {
	a.closed.Store(true)
	a.PaseAcceptor.Close()
}

func (k *keptAcceptors) PaseAcceptor(opening bridge.WindowOpening) (bridge.PaseAcceptor, error) {
	k.mu.Lock()
	asked := k.asked
	k.asked = nil
	k.mu.Unlock()
	if asked != nil {
		asked()
	}
	a, err := k.PaseAcceptorSource.PaseAcceptor(opening)
	if err != nil {
		return nil, err
	}
	kept := &keptAcceptor{PaseAcceptor: a}
	k.mu.Lock()
	k.made = append(k.made, kept)
	k.mu.Unlock()
	return kept, nil
}

// serving are the acceptors a window opened with and did not close.
func (k *keptAcceptors) serving() (out []*keptAcceptor) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, a := range k.made {
		if a.opened.Load() && !a.closed.Load() {
			out = append(out, a)
		}
	}
	return out
}

// keepAcceptors puts a [keptAcceptors] before n's source.
func keepAcceptors(n *Node) *keptAcceptors {
	k := &keptAcceptors{PaseAcceptorSource: n.window}
	n.br.CommissioningWindow().SetPaseAcceptorSource(k)
	return k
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
// R2-P6-conc-2413, R3-conc-3751): a basic window refused while an
// administrator's is open (ErrAdministratorWindowOpen) never touches that
// window's acceptor: the administrator's verifier, or the configured passcode
// of its basic window.
func TestRefusedBasicWindowLeavesTheAdministratorsAcceptor(t *testing.T) {
	t.Parallel()
	for name, params := range map[string]core.OpenWindowParams{
		"enhanced": {CommissioningTimeoutSeconds: 180, Discriminator: 100, PAKEPasscodeVerifier: testVerifier(t), Iterations: 1000, Salt: stopTestSalt},
		"basic":    {CommissioningTimeoutSeconds: 180, Kind: core.WindowKindBasic},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
			ctx, kept := t.Context(), keepAcceptors(n)
			if err := n.br.CommissioningWindow().OpenWindow(ctx, params); err != nil {
				t.Fatalf("administrator OpenWindow: %v", err)
			}
			before := n.Window()
			if err := n.OpenBasicWindow(ctx, windowCreds(t)); !errors.Is(err, bridge.ErrAdministratorWindowOpen) {
				t.Fatalf("OpenBasicWindow = %v, want ErrAdministratorWindowOpen", err)
			}
			if got := kept.serving(); len(got) != 1 || n.Window() != before {
				t.Errorf("after the refused basic window %d acceptors serve window %+v, want the one of %+v", len(got), n.Window(), before)
			}
		})
	}
}

// enhanced is an administrator's window with verifier.
func enhanced(verifier []byte) core.OpenWindowParams {
	return core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Discriminator: 100, PAKEPasscodeVerifier: verifier, Iterations: 1000, Salt: stopTestSalt}
}

// TestWindowOpenedWhileAnAcceptorIsMade: a window opens while the acceptor of
// an administrator's is still made. The other one was first: it keeps its
// acceptor and stays open, unless it is the node's own, which an
// administrator's window replaces — but not with a verifier that is none.
func TestWindowOpenedWhileAnAcceptorIsMade(t *testing.T) {
	t.Parallel()
	good := testVerifier(t)
	offCurve := append([]byte(nil), good...)
	offCurve[len(offCurve)-1] ^= 1
	for name, other := range map[string]struct {
		open     func(ctx context.Context, n *Node) error
		replaced bool
	}{
		"enhanced": {open: func(ctx context.Context, n *Node) error {
			return n.br.CommissioningWindow().OpenWindow(ctx, enhanced(good))
		}},
		"administrator's basic": {open: func(ctx context.Context, n *Node) error {
			return n.br.CommissioningWindow().OpenWindow(ctx, core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Kind: core.WindowKindBasic})
		}},
		"own":        {open: func(ctx context.Context, n *Node) error { return n.OpenOwnWindow(ctx, 0) }, replaced: true},
		"node basic": {open: func(ctx context.Context, n *Node) error { return n.OpenBasicWindow(ctx, windowCreds(t)) }, replaced: true},
	} {
		for kind, late := range map[string][]byte{"valid": good, "off the curve": offCurve} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
				ctx, w, kept := t.Context(), n.br.CommissioningWindow(), keepAcceptors(n)
				var generation uint64
				kept.asked = func() {
					if err := other.open(ctx, n); err != nil {
						t.Errorf("the other window: %v", err)
					}
					generation = w.Snapshot().Generation
				}
				opens := other.replaced && kind == "valid"
				err := w.OpenWindow(ctx, enhanced(late))
				if (err == nil) != opens {
					t.Fatalf("OpenWindow: %v, want it open %v", err, opens)
				}
				if kind == "valid" && !opens && !errors.Is(err, core.ErrAdmCommBusy) {
					t.Errorf("OpenWindow: %v, want Busy", err)
				}
				if st := w.Snapshot(); !st.Open || (st.Generation != generation) != opens {
					t.Errorf("window %+v, the other one was %d, replaced %v", st, generation, opens)
				}
			})
		}
	}
}

// TestOverlappingWindowTransitions opens and closes the window from
// several goroutines — the node's own, basic ones, administrators' — and
// asserts after every close of a round that nothing is left: no acceptor in use,
// no record.
func TestOverlappingWindowTransitions(t *testing.T) {
	t.Parallel()
	n, _, _ := commissionedKeeperNode(t, mdns.NewNoop())
	ctx, w, kept := t.Context(), n.br.CommissioningWindow(), keepAcceptors(n)
	creds, verifier := windowCreds(t), testVerifier(t)
	actions := []func(){
		func() { _ = n.OpenOwnWindow(ctx, 0) },
		func() { _ = n.OpenBasicWindow(ctx, creds) },
		func() {
			_ = w.OpenWindow(ctx, core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Kind: core.WindowKindBasic})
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
		if got := kept.serving(); len(got) != 0 {
			t.Fatalf("round %d: %d acceptors serve no window", round, len(got))
		}
		if s := n.Window(); s.Open || s.CommissioningMode != 0 {
			t.Fatalf("round %d: window %+v, want closed and not advertised", round, s)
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
	ctx, kept := t.Context(), keepAcceptors(n)
	published := 0
	adv.publish = func() {
		published++
		if err := n.CloseWindow(ctx); err != nil {
			t.Errorf("CloseWindow: %v", err)
		}
		if got := kept.serving(); len(got) != 0 {
			t.Error("an acceptor serves after CloseWindow returned")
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
