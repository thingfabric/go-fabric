// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"crypto/rand"
	"fmt"

	"thingfabric.dev/go-fabric/device"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store/memstore"
	"thingfabric.dev/go-fabric/surface"
)

// Example builds the bridge of docs/getting-started/device.md — one on/off
// light under the node's Aggregator — and prints the codes a commissioner
// pairs it with. The stores are in memory (node.StorePorts) where the
// program keeps a SQLite file (node.StorePath); node.New opens no socket,
// so the node is built and stopped without a network. A program calls
// n.Run(ctx) in place of Stop: Start, wait for ctx, Stop.
func Example() {
	ctx := context.Background()
	salt := make([]byte, node.PBKDFSaltMax)
	_, _ = rand.Read(salt) // a SPAKE2+ salt of its own per start, never a constant

	n, err := node.New(ctx, node.Config{
		Surface: surface.Policies{Version: surface.Matter16},
		Commissioning: node.Commissioning{ // change the passcode and discriminator for anything real
			Passcode: 20202021, Discriminator: 3840,
			PBKDFIterations: 1000, Salt: salt,
		},
		ProductDescription: node.ProductDescription{VendorID: 0xFFF1, ProductID: 0x8001}, // CSA test vendor
		BasicInformation: node.BasicInformation{
			VendorName: "example", ProductName: "example-device",
			NodeLabel: "Example bridge", SerialNumber: "EXAMPLE-0001",
		},
		Store: node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = n.Stop(ctx) }()

	light, err := device.NewOnOffLight(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("light-1"), Name: "Desk lamp"})
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := n.Aggregator().Add(ctx, light); err != nil {
		fmt.Println(err)
		return
	}

	payload, err := n.SetupPayload()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("QR code:", payload.QR)
	fmt.Println("Manual code:", payload.Manual)
	// Output:
	// QR code: MT:-24J0AFN00KA0648G00
	// Manual code: 34970112332
}
