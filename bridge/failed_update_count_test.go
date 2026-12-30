// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestFailedUpdateCountIsOneStep: the count of a subscription's failed
// updates moves in whole steps when a failed update and a delivered one
// are taken at the same moment from different goroutines (the ACK pump,
// and the reporter taking the peer's Success StatusResponse). Either order
// is a count the two steps make one after the other — the delivered update
// last leaves nothing counted, the failed one last leaves one — and no
// other count is ever left.
func TestFailedUpdateCountIsOneStep(t *testing.T) {
	t.Parallel()
	const (
		subID  = uint32(77)
		rounds = 2000
	)
	errSend := errors.New("send failed")
	for round := range rounds {
		b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
		sub := b.plantTarget(subID, subTarget{})
		b.setFailedUpdates(subID, 1)

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			b.noteSubscriptionSendError(sub, "report", errSend)
		})
		wg.Go(func() {
			<-start
			b.noteUpdateDelivered(sub, nil, time.Time{})
		})
		close(start)
		wg.Wait()

		raw, counted := b.failedUpdatesOf(subID)
		if counted && raw != 1 {
			t.Fatalf("round %d: %v failed updates counted after a failed and a delivered update, want none or 1", round, raw)
		}
	}
}

// TestFailedUpdateCountDoesNotOutliveItsSubscription: no count of failed
// updates is kept for a subscription whose routing is released — not for
// a report whose send fails after the release, and not for a failure taken
// at the same moment as the one that reaches the cap and reaps the
// subscription.
func TestFailedUpdateCountDoesNotOutliveItsSubscription(t *testing.T) {
	t.Parallel()
	const subID = uint32(91)
	errSend := errors.New("send failed")
	kept := func(b *Bridge) bool {
		_, count := b.failedUpdatesOf(subID)
		return count
	}

	t.Run("a failure after the release", func(t *testing.T) {
		t.Parallel()
		b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
		sub := b.plantTarget(subID, subTarget{})
		_ = b.subscriptionManagerLocked().Close(subID)
		b.noteSubscriptionSendError(sub, "report", errSend)
		if st := reportStateOf(sub); st.failed != 0 {
			t.Error("after the release: failure count kept")
		}
	})

	t.Run("a failure beside the one that reaps", func(t *testing.T) {
		t.Parallel()
		for round := range 2000 {
			b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
			sub := b.plantTarget(subID, subTarget{})
			b.setFailedUpdates(subID, sendErrorRetryLimit)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for range 2 {
				wg.Go(func() {
					<-start
					b.noteSubscriptionSendError(sub, "report", errSend)
				})
			}
			close(start)
			wg.Wait()
			if _, live := b.plantedTarget(subID); live {
				t.Fatalf("round %d: the subscription was not reaped", round)
			}
			if kept(b) {
				t.Fatalf("round %d: after the reap: failure count kept", round)
			}
		}
	})
}
