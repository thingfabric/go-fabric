// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.51.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/store"
)

func pair(ctx context.Context, c *controller.Controller, code string, opts controller.PairOptions) (*client.Node, error) {
	return c.Pair(ctx, controller.ByCode(code), opts)
}

func setGroup(ctx context.Context, c *controller.Controller, set store.GroupKeySet) error {
	return c.Groups().Set(ctx, controller.Group{ID: 0x0102, KeySet: set})
}
