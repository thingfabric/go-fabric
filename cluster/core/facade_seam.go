// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/facadeseam"
	"thingfabric.dev/go-fabric/store"
)

func init() {
	facadeseam.SetOwedFabricEvent = func(o *OperationalCredentials, fn func(ctx context.Context, hooks, ack func(context.Context))) {
		o.mu.Lock()
		o.facadeOwedFabricEvent = fn
		o.mu.Unlock()
	}
	facadeseam.SetFabricStays = func(o *OperationalCredentials, fn func(fabricIndex datatype.FabricIndex)) {
		o.mu.Lock()
		o.facadeFabricStays = fn
		o.mu.Unlock()
	}
	facadeseam.SetRollbackOwed = func(o *OperationalCredentials, fn func(retry func(ctx context.Context) (done bool))) {
		o.mu.Lock()
		o.facadeRollbackOwed = fn
		o.mu.Unlock()
	}
}

// oweRollback has the node facade try again the rollback the store refused
// (internal/facadeseam.SetRollbackOwed). Without one the next fail-safe or start
// does.
func (o *OperationalCredentials) oweRollback() {
	o.mu.RLock()
	owed := o.facadeRollbackOwed
	o.mu.RUnlock()
	if owed != nil {
		owed(o.retryRollback)
	}
}

// retryRollback rolls back what the store refused to, unless a fail-safe is armed:
// its end does, and owes again what is still refused, as this does.
func (o *OperationalCredentials) retryRollback(ctx context.Context) (done bool) {
	if o.failSafe != nil {
		if _, armed := o.failSafe.FailSafeFabric(); armed {
			return true
		}
	}
	added, updated := o.rollbackPending(ctx)
	o.reportRolledBack(ctx, added, updated)
	return true
}

// rollbackPending is rollbackPendingLocked under nocMu, for a caller that reports it.
func (o *OperationalCredentials) rollbackPending(ctx context.Context) (added, updated []store.FabricRecord) {
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	added, updated, _ = o.rollbackPendingLocked(ctx)
	return added, updated
}

// tellFabricStays tells the node facade that fabricIndex stays although its
// OnFabricLeaving callbacks ran (internal/facadeseam.SetFabricStays).
func (o *OperationalCredentials) tellFabricStays(fabricIndex datatype.FabricIndex) {
	o.mu.RLock()
	stays := o.facadeFabricStays
	o.mu.RUnlock()
	if stays != nil {
		stays(fabricIndex)
	}
}

// deliverOwedFabricEvent runs hooks, the fan-out of a rollback that
// landed, and then acknowledges the owed events of kind the store held
// for fabricIndex before hooks ran (owedFabricEventIDs) — through the
// node facade's slot when it is set
// (internal/facadeseam.SetOwedFabricEvent), which acknowledges only once
// the ObserveAsync hooks hooks queued ran; directly otherwise. nocMu is
// not held.
func (o *OperationalCredentials) deliverOwedFabricEvent(ctx context.Context, kind store.FabricPending, fabricIndex datatype.FabricIndex, hooks func(context.Context)) {
	o.mu.RLock()
	deliver := o.facadeOwedFabricEvent
	o.mu.RUnlock()
	ids := o.owedFabricEventIDs(ctx, kind, fabricIndex)
	ack := func(ctx context.Context) { o.ackOwedFabricEventIDs(ctx, fabricIndex, ids) }
	if deliver == nil {
		hooks(ctx)
		ack(ctx)
		return
	}
	deliver(ctx, hooks, ack)
}
