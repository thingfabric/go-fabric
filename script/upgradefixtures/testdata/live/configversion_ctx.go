// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.22.2 v0.23.0 v0.24.0 v0.39.0 v0.45.0 v0.51.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/node"
)

func raiseConfigurationVersion(ctx context.Context, agg *node.Aggregator) error {
	return agg.IncreaseConfigurationVersions(ctx, endpointKey("lamp:1"))
}
