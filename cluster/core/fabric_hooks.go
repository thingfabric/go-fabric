// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"log/slog"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
)

// observerPanic is the log message of a hook's panic a root server
// contained.
const observerPanic = "matter.core.observer.panic"

// fabricEvent is what the listeners of a fabric hook receive: the
// context of the request or rollback that fired it and the fabric.
type fabricEvent struct {
	ctx         context.Context
	fabricIndex datatype.FabricIndex
}

// fabricHooks are the callbacks of one fabric hook
// ([GeneralCommissioning.OnCommissioningComplete],
// [OperationalCredentials.OnFabricRemoved],
// [OperationalCredentials.OnFabricUpdated]): an [observe.Listeners] that
// takes the hook's two-argument form. Delivery runs inline on the
// emitting goroutine, in registration order, each callback guarded so that
// a panic is logged and the next one still runs (ADR 0025 principles 8
// and 10).
type fabricHooks struct {
	l observe.Listeners[fabricEvent]
}

// add registers fn and returns its stop; a nil fn registers nothing.
func (h *fabricHooks) add(fn func(ctx context.Context, fabricIndex datatype.FabricIndex)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return h.l.Add(func(e fabricEvent) { fn(e.ctx, e.fabricIndex) })
}

// emit runs every registered callback with ctx and fabricIndex; a panic
// is logged under event and the rest still run.
func (h *fabricHooks) emit(ctx context.Context, logger *slog.Logger, event string, fabricIndex datatype.FabricIndex) {
	h.l.Emit(logger, observerPanic, event, fabricEvent{ctx: ctx, fabricIndex: fabricIndex})
}
