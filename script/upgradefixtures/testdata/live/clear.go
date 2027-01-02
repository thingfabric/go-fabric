// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.8.4 v0.12.0 v0.22.2

package main

import (
	"context"
	"database/sql"
	"encoding/hex"

	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

var sealerKey []byte // no release of this file seals

const dsn = "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

var nodeDB *sql.DB

func openNode(ctx context.Context, path, listen string) *node.Node {
	nodeDB = must1(sql.Open("sqlite", "file:"+path+dsn))
	cfg := nodeConfig()
	cfg.Store = node.Store{DB: nodeDB}
	cfg.Advertiser = mdns.NewNoop()
	cfg.Network = node.Network{Listen: listen, PreferIPv4: true}
	return newNode(ctx, cfg)
}

func stopNode(ctx context.Context, n *node.Node) {
	must(n.Stop(ctx))
	must(nodeDB.Close())
}

func openStore(ctx context.Context, path string) (storePort, func()) {
	db := must1(sql.Open("sqlite", "file:"+path+dsn))
	must(sqlitestore.Apply(ctx, db))
	return store.New(db), func() { must(db.Close()) }
}

// writeVID keeps the VID verification data as cluster/core of these releases
// does: two settings in hex.
func writeVID(ctx context.Context, st storePort, exp *expectation) {
	must(st.SetSetting(ctx, "matter.fabric.1.vid.statement", hex.EncodeToString(exp.VID.Statement)))
	must(st.SetSetting(ctx, "matter.fabric.1.vid.vvsc", hex.EncodeToString(exp.VID.VVSC)))
}

func writeKeyMap(ctx context.Context, st storePort) {
	must(st.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: 1, GroupID: 0x0101, GroupKeySetID: 42}))
	must(st.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: 1, GroupID: 0x0102, GroupKeySetID: 42}))
}

func lastWrites(context.Context, storePort, *expectation) {}
