// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"fmt"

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

// emitIn queues an event of the operation tx belongs to: emitted once tx commits,
// behind the change it goes with ([specserver.Tx.EmitEvent]). Whoever tells the
// server's changes emits it, so a hook of the host that fails or blocks is not
// this operation's; an event outside EventList is refused now
// ([specserver.ErrNotEmitted]).
func emitIn(tx *specserver.Tx, eventID datatype.EventID, data any) error {
	if err := tx.EmitEvent(eventID, data); err != nil {
		return fmt.Errorf("energy: %w", err)
	}
	return nil
}

// attrs is a set of attribute values the server builds itself, as the
// [specserver.Patch] a host set stores.
type attrs map[datatype.AttributeID]any

// AttributeValues implements [specserver.Patch].
func (a attrs) AttributeValues() map[datatype.AttributeID]any { return a }
