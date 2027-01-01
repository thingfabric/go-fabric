// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.23.0 v0.36.1 v0.37.0 v0.45.0 v0.51.0

package main

import (
	"bytes"
	"context"
	"database/sql"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/store"
)

var sealerKey = bytes.Repeat([]byte{0x42}, 32)

func openStores(ctx context.Context, db *sql.DB) (*store.Store, *sqlstore.Store) {
	if variant() != "sealed" {
		return store.New(db), sqlstore.New(db)
	}
	s := must1(store.NewAESGCMSealer(sealerKey))
	return must1(store.NewSealed(ctx, db, s)), must1(sqlstore.NewSealed(ctx, db, s))
}

func configure(cfg *controller.Config) {
	cfg.KeepOnboardingCodes = true
	if variant() == "sealed" {
		cfg.Sealer = must1(store.NewAESGCMSealer(sealerKey))
	}
	configureCA(cfg)
}

// extras adds a group the controller sends to and reads the onboarding codes
// it keeps.
func extras(ctx context.Context, c *controller.Controller, nodes []*client.Node, exp *controllerExpectation, sec *controllerSecrets) {
	set := store.GroupKeySet{GroupKeySetID: 42, EpochKey0: bytesOf(0xD0), EpochStart0: 1000}
	must(setGroup(ctx, c, set))
	exp.GroupKeySets = []keySet{{Fabric: 1, ID: 42, Starts: [3]uint64{1000}}}
	exp.KeyMap = []keyMapping{{Fabric: 1, Group: 0x0102, KeySet: 42}}
	sec.GroupKeys["1/42"] = [][]byte{set.EpochKey0}
	for _, n := range nodes {
		code, ok := n.OnboardingCode()
		if !ok {
			panic("the controller kept no onboarding code")
		}
		sec.Codes[n.ID()] = code.Code.Reveal()
	}
	consent(ctx, c, nodes[0], exp)
}
