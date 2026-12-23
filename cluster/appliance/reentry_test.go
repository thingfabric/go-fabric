// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package appliance_test

import (
	"context"
	"sync"
	"testing"

	mwo "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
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

// TestMicrowaveObserverCallsBack: an observer of a command's CookTime
// change — SetCookingParameters, AddMoreTime, both stored under the
// server's command mutex — calls back into the server from inside the
// change: a command that takes the mutex again, and a host setter.
func TestMicrowaveObserverCallsBack(t *testing.T) {
	t.Parallel()
	srv := newMicrowave(t, &oven{}, mwo.FeaturePowerAsNumber)
	r := observe(srv)
	ctx := context.Background()
	r.run(t, "SetCookingParameters", func(ctx context.Context) error {
		_, err := srv.MatterInvoke(ctx, mwo.CmdAddMoreTime, mwo.AddMoreTimeRequest{TimeToAdd: 10})
		return err
	}, func() error {
		_, err := srv.MatterInvoke(ctx, mwo.CmdSetCookingParameters, mwo.SetCookingParametersRequest{CookTime: ptr(uint32(120))})
		return err
	})
	if got := srv.CookTime(); got != 130 {
		t.Fatalf("CookTime %d, want 130", got)
	}
	r.run(t, "AddMoreTime", func(ctx context.Context) error {
		return srv.SetCookTime(ctx, 300)
	}, func() error {
		_, err := srv.MatterInvoke(ctx, mwo.CmdAddMoreTime, mwo.AddMoreTimeRequest{TimeToAdd: 20})
		return err
	})
	if got := srv.CookTime(); got != 300 {
		t.Fatalf("CookTime %d, want the observer's 300", got)
	}
}
