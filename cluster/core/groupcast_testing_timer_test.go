// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestGroupcastTestingTimerMayWait: an embedder's TestingTimer may fire
// while it is armed, and its cancellation may wait for a running callback;
// neither deadlocks, and the period ends in both.
func TestGroupcastTestingTimerMayWait(t *testing.T) {
	underTest := func(t *testing.T, f *gcFixture) datatype.FabricIndex {
		t.Helper()
		v, _ := f.gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004)
		return v.(datatype.FabricIndex)
	}
	run := func(t *testing.T, f *gcFixture, op uint8) {
		t.Helper()
		done := make(chan contract.Status, 1)
		go func() {
			_, st := f.invoke(as(1, 5), 0x05, groupcastdef.GroupcastTestingRequest{TestOperation: groupcastdef.GroupcastTestingEnum(op)})
			done <- st
		}()
		select {
		case st := <-done:
			if st != contract.StatusSuccess {
				t.Fatalf("GroupcastTesting: %v", st)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("GroupcastTesting does not return")
		}
	}
	t.Run("fires while armed", func(t *testing.T) {
		f := newGCFixtureWith(t, 1, func(cfg *core.GroupcastConfig) {
			cfg.TestingTimer = func(_ time.Duration, fire func()) func() { fire(); return func() {} }
		})
		run(t, f, 1)
		if got := underTest(t, f); got != 0 {
			t.Errorf("FabricUnderTest %d after the period, want 0", got)
		}
	})
	t.Run("cancellation waits for the callback", func(t *testing.T) {
		f := newGCFixtureWith(t, 1, func(cfg *core.GroupcastConfig) {
			cfg.TestingTimer = func(_ time.Duration, fire func()) func() {
				return func() {
					ended := make(chan struct{})
					go func() { fire(); close(ended) }()
					<-ended
				}
			}
		})
		run(t, f, 1)
		if got := underTest(t, f); got != 1 {
			t.Fatalf("FabricUnderTest %d in the period, want 1", got)
		}
		run(t, f, 0)
		if got := underTest(t, f); got != 0 {
			t.Errorf("FabricUnderTest %d after Disable, want 0", got)
		}
	})
}
