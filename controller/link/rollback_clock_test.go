// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/link"
)

// TestRollbackBoundOnTheConfiguredClock: a rollback outlives the apply's
// context and ends when Config.Clock passes its bound.
func TestRollbackBoundOnTheConfiguredClock(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
	apply, end := context.WithCancel(t.Context())
	end()
	ctx, cancel := link.RollbackContext(apply, link.New(link.Config{Clock: clk}))
	defer cancel()
	clk.Advance(link.DefaultRollbackTimeout - time.Nanosecond)
	if err := ctx.Err(); err != nil {
		t.Fatalf("before the bound: %v", err)
	}
	clk.Advance(time.Nanosecond)
	if err := ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("at the bound: %v", err)
	}
}
