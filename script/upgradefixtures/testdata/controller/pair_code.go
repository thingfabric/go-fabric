// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.13.0 v0.23.0 v0.36.1 v0.37.0 v0.45.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
)

func pair(ctx context.Context, c *controller.Controller, code string, opts controller.PairOptions) (*client.Node, error) {
	return c.Pair(ctx, code, opts)
}
