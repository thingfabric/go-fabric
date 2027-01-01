// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.13.0

package main

import (
	"context"
	"database/sql"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/store"
)

var sealerKey []byte // the release does not seal

func openStores(_ context.Context, db *sql.DB) (*store.Store, *sqlstore.Store) {
	return store.New(db), sqlstore.New(db)
}

func configure(*controller.Config) {}

func extras(_ context.Context, _ *controller.Controller, _ []*client.Node, exp *controllerExpectation, _ *controllerSecrets) {
	exp.LeftOut = append(exp.LeftOut, "onboarding codes, group keys, intermediate CA: the release's controller keeps none")
}
