// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package icd_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/icd"
)

// TestAwaitAwakeSaysWhyItEnded: a wait for a sleeping peer answers with what
// ended it, whatever happened to the peer before the waiter ran again.
func TestAwaitAwakeSaysWhyItEnded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		end  func(w *icd.PeerWakefulness)
		want icd.AwaitResult
	}{
		{"a Check-In", func(w *icd.PeerWakefulness) { w.NoteCheckIn(nil) }, icd.AwaitAwakeResult},
		{"a message", (*icd.PeerWakefulness).NoteActive, icd.AwaitAwakeResult},
		{"a message, then the registration's end", func(w *icd.PeerWakefulness) { w.NoteActive(); w.Suspend() }, icd.AwaitAwakeResult},
		{"the peer leaves LIT", func(w *icd.PeerWakefulness) { w.SetRequiresAwait(false) }, icd.AwaitNotNeeded},
		{"the peer leaves LIT, then the registration's end", func(w *icd.PeerWakefulness) { w.SetRequiresAwait(false); w.Close() }, icd.AwaitNotNeeded},
		{"the registration's end", (*icd.PeerWakefulness).Suspend, icd.AwaitEnded},
		{"the registration's end, then a new one", func(w *icd.PeerWakefulness) { w.Suspend(); w.Resume() }, icd.AwaitEnded},
		{"the registration's end, then a new one and a message", func(w *icd.PeerWakefulness) { w.Suspend(); w.Resume(); w.NoteActive() }, icd.AwaitEnded},
		{"the peer's removal", (*icd.PeerWakefulness).Close, icd.AwaitEnded},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w, _, _ := litPeer()
				done := make(chan icd.AwaitResult, 1)
				go func() { done <- w.AwaitAwake(t.Context(), time.Minute) }()
				synctest.Wait()
				c.end(w)
				if got := <-done; got != c.want {
					t.Fatalf("the wait ended with %d, want %d", got, c.want)
				}
			})
		})
	}
}

// TestAwaitAwakeBegunAfterTheEnd: a caller that took the wakefulness of a
// sleeping peer before the registration ended gets the same answer when its
// wait begins after that; for a peer that was awake nothing was to wait for.
func TestAwaitAwakeBegunAfterTheEnd(t *testing.T) {
	t.Parallel()
	w, fake, _ := litPeer()
	w.Suspend()
	w.Close()
	if got := w.AwaitAwake(context.Background(), time.Minute); got != icd.AwaitEnded {
		t.Errorf("asleep at the end: %d, want %d", got, icd.AwaitEnded)
	}
	if fake.Pending() != 0 {
		t.Error("the wait armed a timer")
	}
	w, _, _ = litPeer()
	w.NoteActive()
	w.Suspend()
	if got := w.AwaitAwake(context.Background(), time.Minute); got != icd.AwaitAwakeResult {
		t.Errorf("awake at the end: %d, want %d", got, icd.AwaitAwakeResult)
	}
	w, _, _ = litPeer()
	w.Suspend()
	w.Resume()
	w.NoteActive()
	if got := w.AwaitAwake(context.Background(), time.Minute); got != icd.AwaitAwakeResult {
		t.Errorf("registered again and awake: %d, want %d", got, icd.AwaitAwakeResult)
	}
}

// TestPeerTableEndsTheWaits: a peer without a registration, one removed and
// every peer of a closed table is no longer awaited.
func TestPeerTableEndsTheWaits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		end  func(pt *icd.PeerTable)
	}{
		{"unregistered", func(pt *icd.PeerTable) { pt.DeletePeer(7) }},
		{"removed", func(pt *icd.PeerTable) { pt.RemovePeer(7) }},
		{"closed", (*icd.PeerTable).Close},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				pt := icd.NewPeerTable(clocktest.New(modeEpoch), nil)
				pt.AddPeer(icd.Peer{PeerNodeID: 7, Key: make([]byte, 16)}, nil)
				w := pt.WakefulnessFor(7)
				w.SetTimings(wakeTimings)
				w.SetRequiresAwait(true)
				done := make(chan icd.AwaitResult, 1)
				go func() { done <- w.AwaitAwake(t.Context(), time.Minute) }()
				synctest.Wait()
				c.end(pt)
				if got := <-done; got != icd.AwaitEnded {
					t.Fatalf("the wait ended with %d, want %d", got, icd.AwaitEnded)
				}
			})
		})
	}
}

// TestPeerTableKeepsTheWaitWithTheRegistration: whichever of a registration
// and its end comes last decides both what the table holds and whether the
// peer is awaited, when the two run at the same time.
func TestPeerTableKeepsTheWaitWithTheRegistration(t *testing.T) {
	t.Parallel()
	pt := icd.NewPeerTable(clocktest.New(modeEpoch), nil)
	peer := icd.Peer{PeerNodeID: 7, Key: make([]byte, 16)}
	pt.AddPeer(peer, nil)
	w := pt.WakefulnessFor(7)
	w.SetTimings(wakeTimings)
	w.SetRequiresAwait(true)
	for round := range 20000 {
		var both sync.WaitGroup
		both.Go(func() { pt.AddPeer(peer, nil) })
		both.Go(func() { pt.DeletePeer(7) })
		both.Wait()
		// The peer never checks in: awaited, it sleeps.
		if _, registered := pt.PeerFor(7); registered == w.Awake() {
			t.Fatalf("round %d: registered %v, awaited %v", round, registered, !w.Awake())
		}
	}
}
