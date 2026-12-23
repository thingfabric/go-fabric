// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media_test

import (
	"context"
	"sync"
	"testing"

	mpdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	"thingfabric.dev/go-fabric/contract"
)

// reentry arms a change observer that runs the next call it is given
// once, synchronously, from inside the change it is told of — the
// module's contract: an observer may call the server back
// (specserver.AroundStore, server.go).
type reentry struct {
	mu   sync.Mutex
	next func(ctx context.Context) error
	err  error
	ran  bool
}

func observe(srv contract.AttributeChangeNotifier) *reentry {
	r := &reentry{}
	srv.OnAttributeChange(func(ctx context.Context, _ contract.Change) {
		r.mu.Lock()
		fn := r.next
		r.next = nil
		r.mu.Unlock()
		if fn == nil {
			return
		}
		err := fn(ctx)
		r.mu.Lock()
		r.err, r.ran = err, true
		r.mu.Unlock()
	})
	return r
}

// run arms back, runs call and fails when call does not return within
// go test's -timeout — a lock held across the telling deadlocks it — or when
// back did not run or failed.
func (r *reentry) run(t *testing.T, what string, back func(ctx context.Context) error, call func() error) {
	t.Helper()
	r.mu.Lock()
	r.next, r.err, r.ran = back, nil, false
	r.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- call() }()
	// No wall-clock guard (clock.TestSleepRatchet): a deadlock leaves this
	// receive blocked until go test's -timeout, whose goroutine dump names
	// the lock held across the telling.
	if err := <-done; err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ran || r.err != nil {
		t.Fatalf("%s: the observer's call ran %v, err %v", what, r.ran, r.err)
	}
}

// TestMediaObserverCallsBack: an observer of a command's commit — stored
// under the server's command queue — calls back into the server from
// inside the change: a command that takes the queue again, and a host
// set.
func TestMediaObserverCallsBack(t *testing.T) {
	t.Parallel()
	srv, _ := newPlayer(t)
	r := observe(srv)
	ctx := context.Background()
	r.run(t, "Play", func(ctx context.Context) error {
		_, err := srv.MatterInvoke(ctx, mpdef.CmdPause, mpdef.PauseRequest{})
		return err
	}, func() error {
		_, err := srv.MatterInvoke(ctx, mpdef.CmdPlay, mpdef.PlayRequest{})
		return err
	})
	if st := srv.State(ctx).CurrentState; st != mpdef.PlaybackStatePaused {
		t.Fatalf("CurrentState %v, want the observer's Paused", st)
	}
	r.run(t, "Play, host set", func(ctx context.Context) error {
		return srv.SetAttributes(ctx, mpdef.Patch{CurrentState: new(mpdef.PlaybackStateBuffering)})
	}, func() error {
		_, err := srv.MatterInvoke(ctx, mpdef.CmdPlay, mpdef.PlayRequest{})
		return err
	})
	if st := srv.State(ctx).CurrentState; st != mpdef.PlaybackStateBuffering {
		t.Fatalf("CurrentState %v, want the observer's Buffering", st)
	}
}
