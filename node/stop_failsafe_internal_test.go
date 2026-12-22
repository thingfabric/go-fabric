// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// TestStopWaitsForTheFailSafeRollback pins review II R2-P2-stop-06: a
// fail-safe whose expiry fired before Stop runs its rollback on the
// watcher's goroutine; Stop does not return over it — it waits for the
// rollback, bounded by its ctx, and says so when the ctx ends first —
// so no rollback writes into a store Stop closed or a host already
// erased.
func TestStopWaitsForTheFailSafeRollback(t *testing.T) {
	t.Parallel()
	n, fake, _ := commissionedKeeperNode(t, mdns.NewNoop())
	entered := make(chan struct{})
	gate := make(chan struct{})
	var running atomic.Bool
	// A topology participant whose revert blocks: it runs inside the
	// node's role's rollback (failSafeRole.FailSafeExpired).
	n.failSafe.mu.Lock()
	n.failSafe.participants = append(n.failSafe.participants, &blockingParticipant{expired: func() {
		running.Store(true)
		close(entered)
		<-gate
		running.Store(false)
	}})
	n.failSafe.mu.Unlock()
	defer close(gate)
	if err := n.root.failSafe.ArmFailSafeFor(t.Context(), 1, 0); err != nil {
		t.Fatal(err)
	}
	fake.Advance(2 * time.Second)
	<-entered

	// The test's own bound on Stop: the rollback never ends while Stop
	// runs, so a Stop that waits for it gives up at this deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err := n.Stop(ctx)
	if err == nil && running.Load() {
		t.Fatal("Stop returned nil while the fail-safe's rollback still ran")
	}
	if err == nil {
		t.Fatal("Stop returned nil, yet the rollback it would have waited for never ended")
	}
}

// blockingParticipant is a fail-safe participant whose revert runs expired.
type blockingParticipant struct{ expired func() }

func (*blockingParticipant) AttachFailSafe(func() (datatype.FabricIndex, bool), func(uint64)) {}
func (p *blockingParticipant) OnFailSafeExpired(_ context.Context, _ datatype.FabricIndex) {
	p.expired()
}

func (*blockingParticipant) OnCommissioningComplete(_ context.Context, _ datatype.FabricIndex) {}
