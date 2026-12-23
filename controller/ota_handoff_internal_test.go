// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// TestOTAHandoffsCloseWaitsForNodeDeleted: Close waits for every NodeDeleted under
// way, within its ctx, also when another one returned meanwhile (review II,
// R2-C2-conc-2301), and none is begun after it.
func TestOTAHandoffsCloseWaitsForNodeDeleted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := &otaHandoffs{}
		for range 2 {
			if !h.start() {
				t.Fatal("not begun")
			}
		}
		h.done()

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		h.close(ctx) // the bubble's clock ends ctx; a close that ignores it deadlocks the bubble
		if ctx.Err() == nil {
			t.Error("close returned while a NodeDeleted was still running")
		}
		if h.start() {
			t.Error("a NodeDeleted began after close")
		}

		closed := make(chan struct{})
		go func() {
			h.close(context.Background())
			close(closed)
		}()
		synctest.Wait()
		select {
		case <-closed:
			t.Error("close returned while a NodeDeleted was still running")
		default:
		}
		h.done()
		<-closed
		h.close(context.Background())
	})
}
