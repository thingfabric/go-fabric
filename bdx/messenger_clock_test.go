// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bdx_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock/clocktest"
)

// TestMessengerWaitsOnItsClock: the wait for the peer's next message ends when
// the messenger's clock has moved the timeout on, however long the machine's
// clock runs meanwhile.
func TestMessengerWaitsOnItsClock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Unix(1_700_000_000, 0))
		a, _ := newPipe(1178)
		m := bdx.NewMessenger(a, clk, time.Minute)
		ended := make(chan error, 1)
		go func() {
			_, _, err := m.Next(t.Context(), bdx.MessageBlock)
			ended <- err
		}()
		time.Sleep(time.Hour)
		synctest.Wait()
		select {
		case err := <-ended:
			t.Fatalf("the wait ended with the clock standing: %v", err)
		default:
		}
		clk.Advance(time.Minute)
		if err := <-ended; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Next = %v, want the timeout", err)
		}
	})
}
