// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// assertClosed fails t unless Close has set closed. Called after
// synctest.Wait, when Close is durably blocked on the rollback in flight.
func assertClosed(t *testing.T, g *GeneralCommissioning) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.failSafe.closed {
		t.Fatal("Close did not set closed")
	}
}

// TestGeneralCommissioningArmWaitingForARollbackRefusedAfterClose: an
// arm that passed the closed check and waits for a rollback in flight is
// refused with errGencommClosed when Close set closed meanwhile, and the
// server is not armed after it.
func TestGeneralCommissioningArmWaitingForARollbackRefusedAfterClose(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g, err := NewGeneralCommissioning(GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: NewTestBasicInformation(), FailSafeContext: NewTestFailSafe()})
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		g.SetFailSafeSessionCloserForTest(func(context.Context) []datatype.SessionID {
			once.Do(func() { close(entered); <-release })
			return nil
		})
		if err := g.Ctl().ArmFailSafeFor(ctx, 60, 1); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); g.Ctl().ExpireFailSafe(ctx) }() // the rollback in flight
		<-entered
		armErr := make(chan error, 1)
		go func() { armErr <- g.Ctl().ArmFailSafeFor(ctx, 60, 1) }() // waits for the rollback
		synctest.Wait()                                              // the arm is parked on the rollback
		wg.Add(1)
		go func() { defer wg.Done(); _ = g.Close(ctx) }()
		synctest.Wait() // Close set closed and waits for the rollback
		assertClosed(t, g)
		close(release)
		if err := <-armErr; !errors.Is(err, errGencommClosed) {
			t.Errorf("arm across Close: %v, want errGencommClosed", err)
		}
		wg.Wait()
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.failSafe.window != nil {
			t.Error("the fail-safe is armed after Close")
		}
	})
}

// TestGeneralCommissioningArmRunningTheStartHookRefusedAfterClose: an
// arm whose fresh-start hook runs when Close sets closed is refused
// with errGencommClosed and arms nothing.
func TestGeneralCommissioningArmRunningTheStartHookRefusedAfterClose(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g, err := NewGeneralCommissioning(GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: NewTestBasicInformation(), FailSafeContext: NewTestFailSafe()})
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		g.SetOnFailSafeStartingForTest(func(context.Context) (removedFabrics []datatype.FabricIndex) {
			once.Do(func() { close(entered); <-release })
			return nil
		})
		armErr := make(chan error, 1)
		go func() { armErr <- g.Ctl().ArmFailSafeFor(ctx, 60, 1) }()
		<-entered
		closeDone := make(chan struct{})
		go func() { defer close(closeDone); _ = g.Close(ctx) }()
		synctest.Wait() // Close set closed and waits for the rollback
		assertClosed(t, g)
		close(release)
		if err := <-armErr; !errors.Is(err, errGencommClosed) {
			t.Errorf("arm across Close: %v, want errGencommClosed", err)
		}
		<-closeDone
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.failSafe.window != nil {
			t.Error("the fail-safe is armed after Close")
		}
	})
}
