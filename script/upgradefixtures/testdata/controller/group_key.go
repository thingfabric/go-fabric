// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.23.0 v0.36.1 v0.37.0 v0.45.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/store"
)

func setGroup(ctx context.Context, c *controller.Controller, set store.GroupKeySet) error {
	return c.SetGroupKey(ctx, set, 0x0102)
}
