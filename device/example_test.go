// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device_test

import (
	"context"
	"fmt"
	"slices"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/surface"
)

// Example declares the light of docs/getting-started/device.md and watches
// its OnOff attribute. OnChanged runs on every change with its origin: the
// host's own Set here, a controller's write or command once the light is
// added to a node (node.Aggregator.Add) — where the program drives the
// real lamp.
func Example() {
	ctx := context.Background()
	light, err := device.NewOnOffLight(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("light-1"), Name: "Desk lamp"})
	if err != nil {
		fmt.Println(err)
		return
	}
	light.OnOff().OnChanged(func(_ context.Context, s onoffdef.State, c contract.Change) {
		if slices.Contains(c.Attributes, onoffdef.AttrOnOff) {
			fmt.Printf("on=%v (origin %v)\n", s.OnOff, c.Origin)
		}
	})

	on := true
	if err := light.OnOff().Set(ctx, onoffdef.Patch{OnOff: &on}); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("state:", light.OnOff().Get(ctx).OnOff)
	// Output:
	// on=true (origin host set)
	// state: true
}
