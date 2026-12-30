// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestAwaitFlushedReport: the wait for a flushed report's answer ends
// with the peer's StatusResponse, with the context, or after 500 ms on
// the bridge's clock — matter.js's bound for a DataReport of a closed
// subscription (InteractionMessenger.ts:858 at 2fc8945be), not the chunk
// StatusResponse bound — and the waiter is disarmed on every path
// (issue 473).
func TestAwaitFlushedReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fake := clocktest.New(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC))
		b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", Clock: fake}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if bound := b.chunkStatusResponseTimeout(nil, 0); bound <= flushStatusResponseTimeout {
			t.Fatalf("the chunk bound %v does not exceed the flush bound %v; the test cannot tell them apart", bound, flushStatusResponseTimeout)
		}
		wait := func(ctx context.Context, exch datatype.ExchangeID) <-chan struct{} {
			ch := b.armStatusResponseWait(mrp.ExchangeKey{SessionID: 0, ExchangeID: exch, Initiator: true})
			done := make(chan struct{})
			go func() {
				defer close(done)
				b.awaitFlushedReport(ctx, "subscribe.flush", 0, exch, ch)
			}()
			synctest.Wait()
			return done
		}
		ended := func(done <-chan struct{}) bool {
			synctest.Wait()
			select {
			case <-done:
				return true
			default:
				return false
			}
		}

		done := wait(context.Background(), 21)
		if ended(done) {
			t.Fatal("the wait ended before the answer")
		}
		if !b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: 0, ExchangeID: 21, Initiator: true}, contract.StatusSuccess) {
			t.Fatal("the flushed report's exchange had no waiter")
		}
		if !ended(done) {
			t.Fatal("the wait did not end with the answer")
		}
		if b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: 0, ExchangeID: 21, Initiator: true}, contract.StatusSuccess) {
			t.Fatal("the waiter stayed armed after the answer")
		}

		ctx, cancel := context.WithCancel(context.Background())
		done = wait(ctx, 22)
		cancel()
		if !ended(done) {
			t.Fatal("the wait did not end with the context")
		}
		if b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: 0, ExchangeID: 22, Initiator: true}, contract.StatusSuccess) {
			t.Fatal("the waiter stayed armed after the context ended")
		}

		done = wait(context.Background(), 23)
		if armed := fake.Armed(); !slices.Contains(armed, flushStatusResponseTimeout) {
			t.Fatalf("the wait armed %v, want the %v flush bound", armed, flushStatusResponseTimeout)
		}
		fake.Advance(flushStatusResponseTimeout - time.Millisecond)
		if ended(done) {
			t.Fatal("the wait ended before the bound")
		}
		fake.Advance(time.Millisecond)
		if !ended(done) {
			t.Fatalf("the wait did not end after %v", flushStatusResponseTimeout)
		}
		if b.signalStatusResponseRX(mrp.ExchangeKey{SessionID: 0, ExchangeID: 23, Initiator: true}, contract.StatusSuccess) {
			t.Fatal("the waiter stayed armed after the bound")
		}
	})
}
