// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.8.4 v0.12.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/node"
)

func raiseConfigurationVersion(_ context.Context, agg *node.Aggregator) error {
	return agg.IncreaseConfigurationVersion(endpointKey("lamp:1"))
}
