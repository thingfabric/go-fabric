// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.4.0 v0.13.0 v0.23.0 v0.36.1

package main

import (
	"context"

	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
)

func loadCA(_ context.Context, s ca.SettingStore) (ca.Stored, ca.FabricRecord) {
	authority, ok := must2(s.Load())
	fabric, okFabric := must2(s.LoadFabric())
	if !ok || !okFabric {
		panic("no CA or no fabric stored")
	}
	return authority, fabric
}

func loadImage(_ context.Context, s *sqlstore.Store, id string) []client.StoredEndpoint {
	return must1(s.Load(id))
}
