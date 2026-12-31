// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
)

// fakeSCHost is an [scHost] on a fake clock that records the deadlines
// that expired.
type fakeSCHost struct {
	clock   *clocktest.Fake
	expired []sigma1Entry
	during  func()
}

func (h *fakeSCHost) clk() clock.Clock { return h.clock }

func (h *fakeSCHost) sigma1DeadlineExpired(key HandshakeKey, seq uint64) {
	if h.during != nil {
		h.during()
	}
	h.expired = append(h.expired, sigma1Entry{key: key, rec: sigma1Record{seq: seq}})
}

// TestSCRouterDeadlineCallsTheHost: a record's deadline reaches the host
// with the record's key and seq, and one replaced in the meantime is
// stopped — the replacing record's deadline alone fires.
func TestSCRouterDeadlineCallsTheHost(t *testing.T) {
	t.Parallel()
	h := &fakeSCHost{clock: clocktest.New(time.Unix(1_700_000_000, 0))}
	var r scRouter
	r.init()
	key := scKey(1)
	if replay, over := r.markSigma1(key, markOfHash([32]byte{1})); replay || over {
		t.Fatalf("markSigma1 = %v, %v; want a fresh record", replay, over)
	}
	if held, _ := r.beganHandshake(h, key, markOfHash([32]byte{1}), false, nil, false, time.Second, nil); !held {
		t.Fatal("beganHandshake found no record")
	}
	if _, over := r.markSigma1(key, markOfHash([32]byte{2})); !over {
		t.Fatal("a Sigma1 of other bytes was not judged over the record")
	}
	if held, _ := r.beganHandshake(h, key, markOfHash([32]byte{2}), true, nil, false, 2*time.Second, nil); !held {
		t.Fatal("beganHandshake over the record found no record")
	}
	h.clock.Advance(3 * time.Second)
	if len(h.expired) != 1 || h.expired[0].key != key || h.expired[0].rec.seq != 2 {
		t.Fatalf("expired deadlines %+v, want the replacing record's (seq 2) alone", h.expired)
	}
}

// TestSCRouterHostCallbacksOutsideTheLocks: a record's deadline calls the
// host with the router's lock free — a host that re-enters the Bridge for
// writing completes — and the router's claim and record paths complete
// while the Bridge's write lock is contended.
func TestSCRouterHostCallbacksOutsideTheLocks(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	h := &fakeSCHost{clock: clocktest.New(time.Unix(1_700_000_000, 0))}
	var reentered int
	h.during = func() {
		if !b.sc.lockFree() {
			t.Error("deadline expiry called the host with the router's lock held")
		}
		b.mu.Lock() // a host that re-enters the bridge
		reentered++
		b.mu.Unlock()
	}
	underWriterPressure(t, b, func() {
		for i := range 50 {
			key := scKey(datatype.ExchangeID(i + 1))
			b.AttachPaseHandlerProvider(nil)
			if got := b.claimPase(key); got != paseClaimTaken {
				t.Fatalf("claimPase = %v, want taken", got)
			}
			_ = b.firstBusyOfClaim()
			b.releasePaseInFlight(key)
			hash := markOfHash([32]byte{byte(i), 1})
			if replay, _ := b.markSigma1Replied(key, hash); replay {
				t.Fatal("a fresh Sigma1 read as a replay")
			}
			b.sc.beganHandshake(h, key, hash, false, nil, false, time.Second, nil)
			b.sc.sigma3Handled(h, key, stepEstablished)
			h.clock.Advance(unsecuredEntryLifetime + time.Second)
			b.forgetSigma1Replied(key)
		}
	})
	if len(h.expired) != 50 || reentered != 50 {
		t.Fatalf("%d deadlines reached the host, %d re-entered the bridge, want 50", len(h.expired), reentered)
	}
}
