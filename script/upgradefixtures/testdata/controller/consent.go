// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.36.1 v0.37.0 v0.45.0 v0.51.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
)

// consent allows an update of the node no image is there for, so it waits.
func consent(ctx context.Context, c *controller.Controller, n *client.Node, exp *controllerExpectation) {
	addr, _ := n.PeerAddress()
	must1(c.SoftwareUpdates().AddUpdateConsent(ctx, addr, controller.OTATarget{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 99}))
	if !c.SoftwareUpdates().HasConsent(addr, 99) {
		panic("the consent was not kept")
	}
	exp.ConsentVersion = 99
}
