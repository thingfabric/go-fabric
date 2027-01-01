// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.3.1

package main

import (
	"context"
	"database/sql"
	"log/slog"

	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// writeRelease starts and stops the release's node twice on the database, for
// its boot counter, its operating time and a ConfigurationVersion it raised.
func writeRelease(ctx context.Context, db *sql.DB, st *store.Store, exp *expectation) {
	exp.OTAState = []byte("fixture requestor state")
	must(st.SaveOTARequestorState(ctx, exp.OTAState))
	must(st.ReplaceDefaultOTAProviders(ctx, 1, []store.OTAProviderLocation{{FabricIndex: 1, ProviderNodeID: 0x3003, Endpoint: 1}}))
	exp.OTAProviders = []otaProvider{{Fabric: 1, Node: 0x3003, Endpoint: 1}}
	for range 2 {
		n := must1(node.New(node.Config{
			Network:            node.Network{Listen: "127.0.0.1:0", PreferIPv4: true},
			Commissioning:      node.Commissioning{Passcode: 20202021, Discriminator: 3840, PBKDFIterations: 1000, Salt: []byte("SPAKE2P Key Salt")},
			ProductDescription: node.ProductDescription{VendorID: 0xFFF1, ProductID: 0x8001},
			BasicInformation: node.BasicInformation{
				VendorName: "Fixture vendor", ProductName: "Fixture product", NodeLabel: "before", SerialNumber: "FIXTURE-1",
				HardwareVersion: 1, HardwareVersionString: "1", SoftwareVersion: 1, SoftwareVersionString: "1",
			},
			Store: node.Store{DB: db}, Advertiser: mdns.NewNoop(), Logger: slog.New(slog.DiscardHandler),
		}))
		for _, key := range []string{"lamp:1", "lamp:3", "lamp:4", "switch:1"} {
			must(n.Aggregator().Add(ctx, must1(device.NewOnOffLight(device.Options{StableKey: endpoint.StringKey(key), Name: key}))))
		}
		must(n.Start(ctx))
		must(n.Aggregator().IncreaseConfigurationVersion(endpoint.StringKey("lamp:1")))
		for _, ep := range n.Bridge().Topology().Endpoints {
			if ep.SourceKey != nil {
				if got := exp.Bridged[ep.SourceKey.String()]; got.Endpoint != ep.ID {
					panic("the node moved " + ep.SourceKey.String())
				}
			}
		}
		must(n.Stop(ctx))
	}
	exp.LeftOut = []string{"sessions and commissioning: the release has no commissioner whose identity a program can take"}
}
