// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.2.0 v0.3.1

package main

import (
	"context"
	"database/sql"
	"encoding/hex"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/store"
)

const scope = "node"

// writeMore writes what the release added to the store, and the settings its
// reference bridge keeps.
func writeMore(ctx context.Context, db *sql.DB, st *store.Store, issued []issuedFabric, exp *expectation) {
	writeRelease(ctx, db, st, exp)
	must(st.UpsertGroupTableEntry(ctx, store.GroupTableEntry{FabricIndex: 1, GroupID: 0x0102, GroupName: "Ground floor", Endpoints: []uint16{2, 4}}))
	exp.Groups = []groupEntry{{Fabric: 1, Group: 0x0102, Name: "Ground floor", Endpoints: []uint16{2, 4}}}
	must(st.UpsertGroupcastGroup(ctx, store.GroupcastGroup{FabricIndex: 1, GroupID: 0x0102, McastAddrPolicy: 1, HasAuxiliaryACL: true}))
	peer := issued[0].Controller.NodeID
	must(st.SaveServerSubscription(ctx, 4242, 1, peer, must1(subscription.MarshalPeerSubscription(subscription.PeerSubscription{
		SubscriptionID: 4242, FabricIndex: 1, PeerNodeID: peer, MaxIntervalCeiling: 300, MaxInterval: 300,
		AttributeRequests: []im.ConcreteAttributePath{{Cluster: 0x28, Attribute: 5, HasEndpoint: true, HasCluster: true, HasAttribute: true}},
	}))))
	exp.Subscriptions = []subscriptionRow{{ID: 4242, Fabric: 1, Peer: peer}}
	lamp := exp.Bridged["lamp:1"]
	lamp.Label = "Kitchen lamp"
	exp.Bridged["lamp:1"] = lamp
	must(st.SetSetting(ctx, "bridged_node_label.lamp:1", lamp.Label))
	exp.VID = &vidData{Fabric: 1, Statement: append([]byte{0x21}, bytesOf(0x30)...), VVSC: bytesOf(0x50)}
	must(st.SetSetting(ctx, "matter.fabric.1.vid.statement", hex.EncodeToString(exp.VID.Statement)))
	must(st.SetSetting(ctx, "matter.fabric.1.vid.vvsc", hex.EncodeToString(exp.VID.VVSC)))
}
