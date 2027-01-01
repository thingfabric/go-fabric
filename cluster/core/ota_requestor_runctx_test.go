// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"
)

type otaRunCtxKey struct{}

// TestOTARequestor_BackgroundWorkCarriesStartValues pins #814: the
// requestor's background work runs under Start's values, not under
// context.Background(); Start's own cancellation does not end it, Stop does.
func TestOTARequestor_BackgroundWorkCarriesStartValues(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, nil)
	start, cancel := context.WithCancel(context.WithValue(context.Background(), otaRunCtxKey{}, "start"))
	if err := h.r.Start(start); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cancel()
	_ = h.r.work.Wait(context.Background())
	got := make(chan context.Context, 1)
	h.r.goRun(func(ctx context.Context) { got <- ctx })
	_ = h.r.work.Wait(context.Background())
	ctx := <-got
	if v := ctx.Value(otaRunCtxKey{}); v != "start" {
		t.Fatalf("background ctx value = %v, want Start's", v)
	}
	if ctx.Err() != nil {
		t.Fatal("background ctx ended with Start's context")
	}
	_ = h.r.Stop(t.Context())
	if ctx.Err() == nil {
		t.Fatal("Stop did not end the background ctx")
	}
}
