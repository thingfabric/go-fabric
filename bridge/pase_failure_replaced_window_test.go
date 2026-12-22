// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// The failed-attempt count of a PASE pairing whose window was replaced while
// it ran — an administrator's window over the node's own, or the node's own
// window restarted. The count is attributed by the window's generation when
// the failure is recorded ([Bridge.recordFailedAttempt]); the PASE failure
// carries no window of its own. These tests hold today's behaviour: which
// failures of the old pairing can still reach the counter after the change,
// and that each that does counts for the new window. They decide nothing
// about whether it should.

// windowChange is one way the window a pairing began in is replaced.
type windowChange struct {
	name    string
	replace func(t *testing.T, r *attemptRig)
}

var windowChanges = []windowChange{
	{"an administrator's window replaces the own", func(t *testing.T, r *attemptRig) { t.Helper(); r.openEnhanced(t) }},
	{"the own window restarts", func(t *testing.T, r *attemptRig) { t.Helper(); r.openOwn(t) }},
}

// TestPaseFailureOfAReplacedWindowWithoutReattach: a host that keeps its
// PASE acceptor across the window change keeps the claim of the pairing in
// progress too, and that pairing's failure — here its claim running out —
// counts for the new window: the next failure of the new window makes two.
func TestPaseFailureOfAReplacedWindowWithoutReattach(t *testing.T) {
	t.Parallel()
	for _, c := range windowChanges {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newAttemptRig(t, newUnstartedBridge(t))
				r.openOwn(t)
				old, other, next := scKey(1), scKey(2), scKey(3)
				if got := r.b.claimPase(old); got != paseClaimTaken {
					t.Fatalf("claimPase(old) = %v, want taken", got)
				}
				c.replace(t, r)
				if !r.b.paseHandshakeOfAnother(other) {
					t.Fatal("the window change released the claim of the pairing in progress")
				}
				time.Sleep(pasePairingTimeout + time.Second)
				if got := r.b.claimPase(other); got != paseClaimTaken {
					t.Fatalf("claimPase(other) after the old claim ran out = %v, want taken", got)
				}
				if got := r.attempts(); got != 1 {
					t.Fatalf("attempts after the old pairing's claim ran out = %d, want 1 (counted)", got)
				}
				time.Sleep(pasePairingTimeout + time.Second)
				if got := r.b.claimPase(next); got != paseClaimTaken {
					t.Fatalf("claimPase(next) = %v, want taken", got)
				}
				if got := r.attempts(); got != 2 {
					t.Fatalf("attempts after the new window's own failure = %d, want 2: the old pairing's failure counted for the new window", got)
				}
			})
		})
	}
}

// TestPaseFailureOfAReplacedWindowAfterReattach: the node facade attaches
// the new window's acceptor at the change (node/commissioning.go, transition
// and installVerifierContext), which frees the claim
// ([Bridge.AttachPaseHandlerProvider]). The old pairing's Pake1 no longer
// reaches a handler and its claim no longer runs out: neither counts.
func TestPaseFailureOfAReplacedWindowAfterReattach(t *testing.T) {
	t.Parallel()
	for _, c := range windowChanges {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newAttemptRig(t, newUnstartedBridge(t))
				r.openOwn(t)
				r.b.attachSharedPaseHandler(noopPaseHandler{})
				old, other := scKey(1), scKey(2)
				if got := r.b.claimPase(old); got != paseClaimTaken {
					t.Fatalf("claimPase(old) = %v, want taken", got)
				}
				c.replace(t, r)
				r.b.attachSharedPaseHandler(noopPaseHandler{})
				if _, begun := r.b.resolvePaseContinuation(old); begun {
					t.Fatal("the old pairing's continuation still reaches a handler after the re-attach")
				}
				time.Sleep(pasePairingTimeout + time.Second)
				if got := r.b.claimPase(other); got != paseClaimTaken {
					t.Fatalf("claimPase(other) = %v, want taken", got)
				}
				if got := r.attempts(); got != 0 {
					t.Fatalf("attempts = %d, want 0: the freed claim of the old pairing counted", got)
				}
			})
		})
	}
}

// heldFailingPaseHandler keeps a Pake1 in its handler until released, then
// fails it as a wrong passcode does.
type heldFailingPaseHandler struct {
	noopPaseHandler
	entered, release chan struct{}
}

func (h heldFailingPaseHandler) ProcessPake1([]byte) (mrp.HandshakeReply, error) {
	close(h.entered)
	<-h.release
	return mrp.HandshakeReply{}, errors.New("refused by the test")
}

// TestPaseFailureOfAReplacedWindowInFlight: a Pake1 the old pairing's
// handler is processing when the window changes and the facade re-attaches
// fails after the change, and that failure counts for the new window — the
// one way the old pairing's failure reaches the counter behind the node
// facade, bounded by the one claim held at a time.
func TestPaseFailureOfAReplacedWindowInFlight(t *testing.T) {
	t.Parallel()
	for _, c := range windowChanges {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newAttemptRig(t, newStartedBridge(t))
				r.openOwn(t)
				h := heldFailingPaseHandler{entered: make(chan struct{}), release: make(chan struct{})}
				r.b.attachSharedPaseHandler(h)
				old, other, next := scKey(1), scKey(2), scKey(3)
				beginPase(t, r.b, old)
				done := make(chan struct{})
				go func() {
					defer close(done)
					_ = r.b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodePake1, old.ExchangeID, false, 0), nil)
				}()
				<-h.entered
				c.replace(t, r)
				r.b.attachSharedPaseHandler(noopPaseHandler{})
				close(h.release)
				<-done
				if got := r.attempts(); got != 1 {
					t.Fatalf("attempts after the in-flight Pake1 failed = %d, want 1 (counted)", got)
				}
				beginPase(t, r.b, other)
				time.Sleep(pasePairingTimeout + time.Second)
				if got := r.b.claimPase(next); got != paseClaimTaken {
					t.Fatalf("claimPase(next) = %v, want taken", got)
				}
				if got := r.attempts(); got != 2 {
					t.Fatalf("attempts after the new window's own failure = %d, want 2: the old pairing's failure counted for the new window", got)
				}
			})
		})
	}
}
