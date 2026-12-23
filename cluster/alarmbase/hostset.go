// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package alarmbase

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// setIn stores patch on srv from origin as a part of tx, the host set it
// belongs to (srv's [specserver.Tx]): told, and the data version
// advanced, when the set commits tx. A nil tx is no host set: the change
// is told at once, under ctx; a tx tells under the ctx it began with.
func setIn(ctx context.Context, srv *specserver.Server, tx *specserver.Tx, origin contract.Origin, patch specserver.Patch) error {
	if tx == nil {
		return srv.SetAttributesFrom(ctx, origin, patch)
	}
	return tx.SetAttributes(origin, patch)
}
