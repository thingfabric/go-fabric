// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.36.1 v0.37.0 v0.45.0 v0.51.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/node"
)

func newLamp(key string) node.Endpoint {
	return must1(device.NewOnOffLight(context.Background(), device.Options{StableKey: endpointKey(key), Name: key}))
}
