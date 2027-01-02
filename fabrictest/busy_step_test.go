// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// TestALongStepBesideABusyTest: a step of a quarter of an hour waits only a few
// seconds for a process that a parallel test keeps at work.
func TestALongStepBesideABusyTest(t *testing.T) {
	site := NewSite(t, Options{})
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for n := uint64(0); !stop.Load(); n++ {
			_ = n * n
		}
	}()
	defer func() { stop.Store(true); <-done }()
	ctx, cancel := context.WithTimeout(t.Context(), 4*busyMost)
	defer cancel()
	if err := site.Step(ctx, 16*time.Minute); err != nil {
		t.Fatal(err)
	}
}
