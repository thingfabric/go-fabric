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

// SetAwaits replaces the check of a node a write waits for.
func SetAwaits(o *Operator, fn func(datatype.NodeID) bool) {
	o.awaits = func(id datatype.NodeID, _ *client.Node) bool { return fn(id) }
}

// RollbackContext is the context of a failed apply's rollback.
func RollbackContext(ctx context.Context, o *Operator) (context.Context, context.CancelFunc) {
	return o.rollbackContext(ctx)
}
