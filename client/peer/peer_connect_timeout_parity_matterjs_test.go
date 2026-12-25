// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

// A port of matter.js packages/protocol/test/peer/PeerConnectTimeoutTest.ts at
// effbe2151: the timeout Peer.connect resolves from the caller's options.
//
// matter.js tests the isolated expression of Peer.ts:457-466; Go tests the
// same contract through Connect itself. The caller's abort signal is the
// Go context, Forever is a negative ConnectionTimeout.

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// connectWith runs Connect on ctx in the background against a peer whose
// only address never answers.
func connectWith(ctx context.Context, t *testing.T, opts ConnectOptions) (h *harness, res <-chan connectResult) {
	t.Helper()
	h = newHarness(t, nil)
	p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1)})
	out := make(chan connectResult, 1)
	go func() {
		s, err := p.Connect(ctx, opts)
		out <- connectResult{s, err}
	}()
	h.sigma1(t, addr1)
	return h, out
}

// expectUnreachableAfter checks that Connect returns UnreachableError
// exactly d after it started.
func expectUnreachableAfter(t *testing.T, h *harness, res <-chan connectResult, d time.Duration) {
	t.Helper()
	h.clock.waitTimer(t, d)
	h.clock.Advance(d - time.Millisecond)
	if !h.clock.hasTimer(time.Millisecond) {
		t.Fatalf("the %v connection timeout is no longer armed 1 ms before it is due", d)
	}
	h.clock.Advance(time.Millisecond)
	var unreachable *UnreachableError
	if r := waitResult(t, res); !errors.As(r.err, &unreachable) {
		t.Fatalf("Connect = %v, want UnreachableError", r.err)
	}
}

// TestPeerConnectTimeout is the describe "Peer.connect timeout semantics"
// without two of its five cases: the default is TestParityTimingDefaults',
// and "normalizes non-positive timeouts to Instant"
// (PeerConnectTimeoutTest.ts:58-63) has no counterpart, since a
// ConnectionTimeout of 0 is the default here and a negative one Forever.
func TestPeerConnectTimeout(t *testing.T) {
	t.Parallel()
	t.Run("falls back to defaultConnectionTimeout when abort is provided without connectionTimeout", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h, res := connectWith(ctx, t, ConnectOptions{})
		expectUnreachableAfter(t, h, res, DefaultTiming().DefaultConnectionTimeout)
	})

	t.Run("uses caller's connectionTimeout when one is supplied alongside abort", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h, res := connectWith(ctx, t, ConnectOptions{ConnectionTimeout: 5 * time.Second}) // PeerConnectTimeoutTest.ts:48
		expectUnreachableAfter(t, h, res, 5*time.Second)
	})

	t.Run("remains unbounded when caller explicitly passes Forever", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			h, res := connectWith(ctx, t, ConnectOptions{ConnectionTimeout: -1})
			// An hour, far past the 90 s default, deadline by deadline:
			// each Sigma1 retransmission fires on its own, and the work it
			// woke arms the next before the clock moves again (a minute's
			// step would fire only those armed in time). Once nothing is
			// armed the rest of the hour passes.
			hour := h.clock.Monotonic() + time.Hour
			for h.clock.Monotonic() < hour {
				synctest.Wait()
				h.udp.drain()
				if _, ok := h.clock.AdvanceToNext(); !ok {
					h.clock.Advance(hour - h.clock.Monotonic())
				}
			}
			synctest.Wait()
			select {
			case r := <-res:
				t.Fatalf("Connect with Forever returned %v", r.err)
			default:
			}
			// Only the caller's abort ends the wait.
			cancel()
			if r := waitResult(t, res); !errors.Is(r.err, context.Canceled) {
				t.Fatalf("Connect after the abort = %v", r.err)
			}
		})
	})
}
