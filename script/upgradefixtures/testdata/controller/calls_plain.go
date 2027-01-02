// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.13.0 v0.23.0

package main

import (
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/node"
)

func newLamp(key string) node.Endpoint {
	return must1(device.NewOnOffLight(device.Options{StableKey: endpointKey(key), Name: key}))
}
