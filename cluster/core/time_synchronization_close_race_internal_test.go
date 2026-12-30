// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestTimeSyncCloseEndsItsContextUnderTheLock: MatterClose ends the
// server's context in the same hold of t.mu that marks it closed. Before,
// it released t.mu in between, and a command in that gap started the
// server again on the context about to end (serverlife's Start is a no-op
// while the context is armed) — a started server with a dead context,
// which no later MatterStart repaired, since MatterStart is idempotent
// while started.
//
// The probe is work the test starts under the server's Life: it waits for
// the Life's context to end — inside the close — and then asks whether
// t.mu is held. Life.Close waits for that work before it returns, so the
// probe runs while MatterClose is inside the close, whatever the Life
// waits with.
func TestTimeSyncCloseEndsItsContextUnderTheLock(t *testing.T) {
	t.Parallel()
	srv, err := NewTimeSynchronization(TimeSynchronizationConfig{Version: versiontest.Profile(), Clock: clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	life, stop := srv.life.Detach(context.Background())
	defer stop()
	probed, held := make(chan struct{}), false
	if err := srv.life.Go(func() {
		defer close(probed)
		<-life.Done()
		if srv.mu.TryLock() {
			srv.mu.Unlock()
			return
		}
		held = true
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterClose(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-probed:
	default:
		t.Fatal("the close returned before the work under the server's context: the probe did not run inside it")
	}
	if !held {
		t.Fatal("the server's context ended outside t.mu: a command between the two starts the server on a dead context")
	}
	// A later start takes effect: the server runs again on a live context.
	if err := srv.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	started, lifeCtx := srv.started, srv.lifeCtx
	srv.mu.Unlock()
	if !started || lifeCtx.Err() != nil {
		t.Fatalf("after MatterClose and MatterStart: started %v, context %v; want started on a live context", started, lifeCtx.Err())
	}
	_ = srv.MatterClose(context.Background())
}
