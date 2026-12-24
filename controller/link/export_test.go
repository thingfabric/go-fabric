// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"context"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// SetBeforeWrite runs fn inside each write's read-modify-write, after the
// recompute and before the write goes out.
func SetBeforeWrite(o *Operator, fn func(Stage, datatype.NodeID)) { o.beforeWrite = fn }

// SetBeforeRestore runs fn inside the Binding restore's
// read-modify-write, after the read.
func SetBeforeRestore(o *Operator, fn func(datatype.NodeID)) { o.beforeRestore = fn }

// SetDelivery replaces what becomes of a request to a node.
func SetDelivery(o *Operator, fn func(datatype.NodeID) client.Delivery) {
	o.delivery = func(_ context.Context, id datatype.NodeID, _ *client.Node) client.Delivery { return fn(id) }
}

// RollbackContext is the context of a failed apply's rollback.
func RollbackContext(ctx context.Context, o *Operator) (context.Context, context.CancelFunc) {
	return o.rollbackContext(ctx)
}

// OfFabric is what a list of an image keeps of its entries.
func OfFabric[T any](list []T, own datatype.FabricIndex, index func(T) datatype.FabricIndex) ([]T, bool) {
	return ofFabric(list, own, index)
}

// Users is how many operations have node or wait for it.
func Users(o *Operator, node datatype.NodeID) int {
	o.locks.mu.Lock()
	defer o.locks.mu.Unlock()
	if k := o.locks.held[node]; k != nil {
		return k.users
	}
	return 0
}
