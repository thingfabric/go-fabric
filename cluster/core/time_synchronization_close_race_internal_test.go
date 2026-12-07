// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
)

// closeProbeContext runs probe the first time its Done channel is asked
// for: the close's wait on it has begun.
type closeProbeContext struct {
	context.Context
	once  sync.Once
	probe func()
}

func (c *closeProbeContext) Done() <-chan struct{} {
	c.once.Do(c.probe)
	return c.Context.Done()
}

// TestTimeSyncCloseEndsItsContextUnderTheLock pins A-2 of the PR 2
// review: MatterClose ends the server's context in the same hold of t.mu
// that marks it closed. Before, it released t.mu in between, and a command
// in that gap started the server again on the context about to end — a
// started server with a dead context, which no later MatterStart repaired.
// The probe runs inside the context's close (serverlife's wait asks ctx
// for Done) and finds t.mu held; before the fix it found it free.
func TestTimeSyncCloseEndsItsContextUnderTheLock(t *testing.T) {
	t.Parallel()
	srv, err := NewTimeSynchronization(TimeSynchronizationConfig{Clock: clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	probed, held := false, false
	ctx := &closeProbeContext{Context: context.Background(), probe: func() {
		probed = true
		if srv.mu.TryLock() {
			srv.mu.Unlock()
			return
		}
		held = true
	}}
	if err := srv.MatterClose(ctx); err != nil {
		t.Fatal(err)
	}
	if !probed {
		t.Fatal("the close never waited on its context: the probe did not run")
	}
	if !held {
		t.Fatal("the server's context ended outside t.mu: a command between the two starts the server on a dead context")
	}
	srv.mu.Lock()
	started := srv.started
	srv.mu.Unlock()
	if started {
		t.Fatal("the server is started after MatterClose")
	}
}
