// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// acceptorSource is a [PaseAcceptorSource] from a function.
type acceptorSource func(opening WindowOpening) (PaseAcceptor, error)

func (f acceptorSource) PaseAcceptor(opening WindowOpening) (PaseAcceptor, error) { return f(opening) }

// testAcceptor resolves every pairing to handler, nil for none.
type testAcceptor struct {
	handler PaseHandler
	closed  func()
}

func (a *testAcceptor) Resolve(HandshakeKey) PaseHandler { return a.handler }

func (*testAcceptor) Opened(uint64) {}

func (a *testAcceptor) Close() {
	if a.closed != nil {
		a.closed()
	}
}

// accepting is a source whose acceptors take whatever they are handed.
func accepting(WindowOpening) (PaseAcceptor, error) {
	return &testAcceptor{handler: &acceptingPaseHandler{}}, nil
}

// TestWindowOpenNotVisibleBeforeItsAcceptor: whoever sees the window open can
// pair with it: while the source makes the acceptor no window reads as open,
// and the first callback of the open meets a PBKDFParamRequest answered. Once
// a close is told — or read — no acceptor is attached. matter.js sets the PASE
// server and the window under one mutex
// (packages/protocol/src/protocol/DeviceCommissioner.ts:246-251 at effbe2151).
func TestWindowOpenNotVisibleBeforeItsAcceptor(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]func(t *testing.T, w *CommissioningWindow) error{
		"own": func(t *testing.T, w *CommissioningWindow) error { t.Helper(); return w.OpenOwnWindow(t.Context(), 0) },
		"administrator's": func(t *testing.T, w *CommissioningWindow) error {
			t.Helper()
			return w.OpenWindow(t.Context(), core.OpenWindowParams{CommissioningTimeoutSeconds: 180, PAKEPasscodeVerifier: kindVerifier})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newUnsecuredRig(t)
				w := NewDisarmedWindowForTest()
				if err := r.b.AttachCommissioningWindow(w); err != nil {
					t.Fatal(err)
				}
				w.SetPaseAcceptorSource(acceptorSource(func(o WindowOpening) (PaseAcceptor, error) {
					if w.isOpen() || r.b.sc.paseHandlerProvider() != nil {
						t.Error("a window is open while its acceptor is made")
					}
					return accepting(o)
				}))
				told := 0
				w.OnTransition(func(st WindowState) {
					told++
					if attached := r.b.sc.paseHandlerProvider() != nil; attached != st.Open {
						t.Errorf("window open %v is told, an acceptor attached %v", st.Open, attached)
					}
					if st.Open {
						p := newPipelinePeer(t, r.b, r.net, 0xC0FFEE)
						if err := p.send(mrp.SCOpcodePBKDFParamRequest, stepExchange, nil, nil); err != nil {
							t.Errorf("PBKDFParamRequest in the open's callback: %v", err)
						}
						p.recv(mrp.SCOpcodePBKDFParamResponse, "a request in the open's callback")
					}
				})
				if err := open(t, w); err != nil {
					t.Fatal(err)
				}
				w.CloseFor(WindowClosedTimeout)
				if told != 2 || r.b.sc.paseHandlerProvider() != nil {
					t.Errorf("told %d times, an acceptor attached %v; want 2, none", told, r.b.sc.paseHandlerProvider() != nil)
				}
				if r.b.paseHandshakeOfAnother(HandshakeKey{}) {
					t.Error("the pairing outlived its window")
				}
			})
		})
	}
}

// TestWindowAndAcceptorAreOneState: read together under load, a window is
// never open without its acceptor and never closed with one — run under -race.
func TestWindowAndAcceptorAreOneState(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	w := NewDisarmedWindowForTest()
	if err := b.AttachCommissioningWindow(w); err != nil {
		t.Fatal(err)
	}
	w.SetPaseAcceptorSource(acceptorSource(accepting))
	stop := make(chan struct{})
	var readers, writers sync.WaitGroup
	for range 2 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				w.mu.RLock()
				open, attached := w.state.open(), b.sc.paseHandlerProvider() != nil
				w.mu.RUnlock()
				if open != attached {
					t.Errorf("window open %v, acceptor attached %v", open, attached)
					return
				}
			}
		})
	}
	for _, act := range []func(){
		func() { _ = w.OpenOwnWindow(t.Context(), 0) },
		func() {
			_ = w.OpenWindow(t.Context(), core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Kind: core.WindowKindBasic})
		},
		func() { _ = w.RevokeWindow(t.Context()) },
		func() { w.CloseFor(WindowClosedByHost) },
	} {
		writers.Go(func() {
			for range 300 {
				act()
			}
		})
	}
	writers.Wait()
	close(stop)
	readers.Wait()
}
