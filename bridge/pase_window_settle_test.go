// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// blockedOpenRig is a started bridge with a commissioning window whose
// transition hook, on the open, signals entered, waits for release and
// only then attaches the PASE acceptor — the node facade's order (the
// window reads as open before its hook attached the acceptor), held open
// for as long as the test needs.
type blockedOpenRig struct {
	b                 *Bridge
	w                 *CommissioningWindow
	peer              *memnet.Conn
	src               *net.UDPAddr
	entered, release  chan struct{}
	opened            chan error
	enteredOnce, rOne sync.Once
}

func newBlockedOpenRig(t *testing.T) *blockedOpenRig {
	t.Helper()
	b, nw := newStartedBridgeNet(t)
	r := &blockedOpenRig{b: b, w: NewCommissioningWindow(CommissioningWindowConfig{}), entered: make(chan struct{}), release: make(chan struct{}), opened: make(chan error, 1)}
	if err := b.AttachCommissioningWindow(r.w); err != nil {
		t.Fatal(err)
	}
	r.w.OnTransition(func() {
		if !r.w.IsOpen() {
			b.AttachPaseHandlerProvider(nil)
			return
		}
		r.enteredOnce.Do(func() { close(r.entered) })
		<-r.release
		b.attachSharedPaseHandler(pake3ReplyHandler{})
	})
	peer := memPeer(t, nw)
	r.peer, r.src = peer, peer.LocalAddr().(*net.UDPAddr)
	t.Cleanup(r.releaseHook)
	go func() { r.opened <- r.w.OpenOwnWindow(context.Background(), 0) }()
	<-r.entered
	if !r.w.IsOpen() {
		t.Fatal("the window does not read as open while its hook runs")
	}
	return r
}

func (r *blockedOpenRig) releaseHook() { r.rOne.Do(func() { close(r.release) }) }

// dispatch sends a PBKDFParamRequest on xid on its own goroutine.
func (r *blockedOpenRig) dispatch(xid uint16) <-chan error {
	done := make(chan error, 1)
	go func() {
		done <- r.b.dispatchSecureChannel(r.src, scHdr(), scProto(mrp.SCOpcodePBKDFParamRequest, datatype.ExchangeID(xid), false, 0), nil)
	}()
	return done
}

// TestBridge_PBKDFParamRequestWaitsForTheWindowTransition pins #721 and
// #720: a PBKDFParamRequest that arrives while the window reads as open
// but its transition hook has not yet attached the PASE acceptor is judged
// once the hook returned, and answered — matter.js sets the PASE
// commissioner first and then opens the window, in one synchronous step
// (packages/protocol/src/protocol/DeviceCommissioner.ts:249-250 at
// db91886c). Before, it reached the fail-closed noop and stayed
// unanswered; the commissioner gave up after its exchange timeout
// ("expected message missing after 11.229s").
func TestBridge_PBKDFParamRequestWaitsForTheWindowTransition(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newBlockedOpenRig(t)
		done := r.dispatch(41)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("the request was judged before the window's transition finished (err %v); the noop drops it unanswered", err)
		default:
		}
		r.releaseHook()
		if err := <-r.opened; err != nil {
			t.Fatalf("OpenOwnWindow: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("PBKDFParamRequest: %v", err)
		}
		buf := make([]byte, 1500)
		_ = r.peer.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := r.peer.ReadFromUDP(buf); err != nil {
			t.Fatalf("no answer to the PBKDFParamRequest that met the window's open: %v", err)
		}
	})
}

// TestBridge_PBKDFParamRequestWaitForTheWindowIsBounded: a transition
// hook that does not return holds a PBKDFParamRequest for
// paseWindowSettleBound, no longer; the request is then judged as the
// window stands, and the transition lets no further request wait.
func TestBridge_PBKDFParamRequestWaitForTheWindowIsBounded(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newBlockedOpenRig(t)
		start := time.Now()
		done := r.dispatch(43)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the request was judged before the window's transition finished")
		default:
		}
		<-done
		if waited := time.Since(start); waited != paseWindowSettleBound {
			t.Errorf("the request waited %v for the window, want the bound %v", waited, paseWindowSettleBound)
		}
		// The transition's one wait ran out: a later request of the same
		// transition is judged at once, not held for another bound.
		later := time.Now()
		if err := <-r.dispatch(45); err == nil {
			t.Error("a request after the transition's wait ran out was answered without an acceptor")
		}
		if held := time.Since(later); held != 0 {
			t.Errorf("a request after the transition's wait ran out was held %v; want it judged at once", held)
		}
		r.releaseHook()
		if err := <-r.opened; err != nil {
			t.Fatalf("OpenOwnWindow: %v", err)
		}
	})
}

// TestBridge_PBKDFParamRequestWaitIsOnePerTransition (Fable M1): only one
// PBKDFParamRequest waits for a transition; every further one of the same
// transition — a flood of fresh initiator ids among them — is judged at
// once and holds no dispatch slot, and the one that waits is still
// answered once the hook attached the acceptor.
func TestBridge_PBKDFParamRequestWaitIsOnePerTransition(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newBlockedOpenRig(t)
		first := r.dispatch(51)
		synctest.Wait()
		for xid := uint16(52); xid < 60; xid++ {
			select {
			case err := <-r.dispatch(xid):
				if err == nil {
					t.Errorf("request %d was answered without an acceptor", xid)
				}
			case <-time.After(paseWindowSettleBound / 2):
				t.Fatalf("request %d waits too; only one request waits per transition", xid)
			}
		}
		select {
		case <-first:
			t.Fatal("the waiting request was judged before the window's transition finished")
		default:
		}
		r.releaseHook()
		if err := <-r.opened; err != nil {
			t.Fatalf("OpenOwnWindow: %v", err)
		}
		if err := <-first; err != nil {
			t.Fatalf("PBKDFParamRequest: %v", err)
		}
		buf := make([]byte, 1500)
		_ = r.peer.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := r.peer.ReadFromUDP(buf); err != nil {
			t.Fatalf("no answer to the request that waited for the window's open: %v", err)
		}
	})
}

// TestBridge_PBKDFParamRequestWithAnAcceptorDoesNotWait: with an acceptor
// attached the request is judged at once even while a transition runs —
// the wait is for the missing acceptor only.
func TestBridge_PBKDFParamRequestWithAnAcceptorDoesNotWait(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newBlockedOpenRig(t)
		r.b.attachSharedPaseHandler(pake3ReplyHandler{})
		select {
		case err := <-r.dispatch(61):
			if err != nil {
				t.Fatalf("PBKDFParamRequest: %v", err)
			}
		case <-time.After(paseWindowSettleBound / 2):
			t.Fatal("a request with an acceptor attached waited for the window's transition")
		}
		r.releaseHook()
		if err := <-r.opened; err != nil {
			t.Fatalf("OpenOwnWindow: %v", err)
		}
	})
}
