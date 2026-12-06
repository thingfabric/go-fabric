// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"context"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/facadeseam"
	"thingfabric.dev/go-fabric/store"
)

func init() {
	facadeseam.SetOwedFabricEvent = func(server any, fn func(context.Context, func(context.Context), func(context.Context))) bool {
		o, ok := server.(*OperationalCredentials)
		if !ok || o == nil {
			return false
		}
		o.mu.Lock()
		o.facadeOwedFabricEvent = fn
		o.mu.Unlock()
		return true
	}
	facadeseam.WithACLWriteLock = func(server any, fn func()) bool {
		a, ok := server.(*AccessControl)
		if !ok || a == nil {
			return false
		}
		a.writeMu.Lock()
		defer a.writeMu.Unlock()
		fn()
		return true
	}
}

// deliverOwedFabricEvent runs hooks, the fan-out of a rollback that
// landed, and then acknowledges the owed events of kind the store held
// for fabricIndex before hooks ran (owedFabricEventIDs, R5-err-5201) —
// through the node facade's slot when it is set
// (internal/facadeseam.SetOwedFabricEvent), which acknowledges only once
// the ObserveAsync hooks hooks queued ran (review II, R4-err-4751b,
// decisions 616, 622); directly otherwise. nocMu is not held.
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
