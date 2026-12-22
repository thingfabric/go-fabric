// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package hostcall_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/hostcall"
)

type moduleKey struct{}

func (moduleKey) ModuleRequestKey() {}

type hostKey struct{}

func TestEnterMasksModuleKeysAndKeepsHostValues(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(context.Background(), hostKey{}, "surface")
	ctx = context.WithValue(ctx, moduleKey{}, "subject")

	got := hostcall.Enter(ctx)
	if v := got.Value(moduleKey{}); v != nil {
		t.Errorf("module key: got %v, want nil", v)
	}
	if v := got.Value(hostKey{}); v != "surface" {
		t.Errorf("host key: got %v, want surface", v)
	}
	// A module value put on the entered context is answered again: only
	// the ones below the entry are masked.
	again := context.WithValue(got, moduleKey{}, "commit")
	if v := again.Value(moduleKey{}); v != "commit" {
		t.Errorf("re-added module key: got %v, want commit", v)
	}
}

func TestEnterStripsCancellationAndDeadline(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	cancel()

	got := hostcall.Enter(ctx)
	if err := got.Err(); err != nil {
		t.Errorf("Err: %v, want nil", err)
	}
	if got.Done() != nil {
		t.Error("Done: want nil")
	}
	if _, ok := got.Deadline(); ok {
		t.Error("Deadline: want none")
	}
	// A context derived from the entry may be cancelled on its own.
	child, stop := context.WithCancel(got)
	stop()
	if child.Err() == nil {
		t.Error("child of the entry: want cancelled")
	}
}

func TestEnterIsIdempotentAndNilSafe(t *testing.T) {
	t.Parallel()
	once := hostcall.Enter(context.Background())
	if twice := hostcall.Enter(once); twice != once {
		t.Error("Enter of an entered context: want it unchanged")
	}
	//nolint:staticcheck // a nil context is what the guard is for
	if got := hostcall.Enter(nil); got == nil {
		t.Error("Enter(nil): want a context")
	}
}

func TestTellLaterHandsTheTellingToTheCaller(t *testing.T) {
	t.Parallel()
	told := 0
	tell := func() { told++ }
	hostcall.Tell(context.Background(), tell)
	hostcall.Tell(nil, tell) //nolint:staticcheck // a host's nil context
	if told != 2 {
		t.Fatalf("told %d times, want at once", told)
	}
	var held []func()
	ctx := hostcall.TellLater(context.Background(), func(f func()) { held = append(held, f) })
	hostcall.Tell(ctx, tell)
	if told != 2 || len(held) != 1 {
		t.Fatalf("told %d times, held %d", told, len(held))
	}
	hostcall.Tell(hostcall.Enter(ctx), tell) // a host call made with the ctx tells its own
	if told != 3 {
		t.Errorf("an entered context still defers")
	}
}
