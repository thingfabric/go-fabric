// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.1.0

package main

import (
	"context"
	"database/sql"

	"thingfabric.dev/go-fabric/store"
)

const scope = "node"

// writeMore keeps a subscription in the release's own table. It has no
// setting for a bridged device's label.
func writeMore(ctx context.Context, _ *sql.DB, st *store.Store, issued []issuedFabric, exp *expectation) {
	must1(st.SavePersistentSubscription(ctx, store.PersistentSubscriptionRecord{
		FabricIndex: 1, NodeID: issued[0].Controller.NodeID, PathsJSON: `[{"Endpoint":0,"Cluster":40,"Attribute":5}]`, IntervalsJSON: must1(store.MarshalIntervals(1, 300)),
	}))
	exp.LeftOut = []string{"bridged labels, scenes, group table, UniqueID of a bridged endpoint: the release stores none"}
}
