// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.37.0 v0.45.0 v0.51.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
)

func loadCA(ctx context.Context, s ca.SettingStore) (ca.Stored, ca.FabricRecord) {
	authority, ok := must2(s.Load(ctx))
	fabric, okFabric := must2(s.LoadFabric(ctx))
	if !ok || !okFabric {
		panic("no CA or no fabric stored")
	}
	return authority, fabric
}

func loadImage(ctx context.Context, s *sqlstore.Store, id string) []client.StoredEndpoint {
	return must1(s.Load(ctx, id))
}
