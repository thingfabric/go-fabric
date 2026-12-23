// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sensing

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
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

// markIn is srv's MarkChanged(attrIDs...) as a part of tx, as [setIn].
func markIn(ctx context.Context, srv *specserver.Server, tx *specserver.Tx, attrIDs ...datatype.AttributeID) error {
	if tx == nil {
		return srv.MarkChanged(ctx, attrIDs...)
	}
	return tx.MarkChanged(attrIDs...)
}

// attrs is a set of attribute values the server builds itself, as the
// [specserver.Patch] a host set stores.
type attrs map[datatype.AttributeID]any

// AttributeValues implements [specserver.Patch].
func (a attrs) AttributeValues() map[datatype.AttributeID]any { return a }
