// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"fmt"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
)

// Example is the stack of docs/getting-started/controller.md: one fabric in
// a SQLite file, a node paired by its QR code, its endpoint 1 toggled. It
// needs a device on the network to pair, so it is compiled and not run; the
// same flow runs in process on a fabrictest site, whose ControllerConfig
// hands controller.New a configuration wired to the site (see the fabrictest
// package's example).
func Example() {
	ctx := context.Background()
	db, err := controller.OpenDB("controller.db")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()

	c, err := controller.New(ctx, controller.Config{
		Version:     controller.Matter16,
		DB:          db,
		Attestation: attestation.TestStore(), // the CSA test PAAs: development devices only
		Listen:      "[::]:0",
		Label:       "example",
		ManualStart: true,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()

	n, err := c.Pair(ctx, controller.ByCode("MT:-24J0AFN00KA0648G00"), controller.PairOptions{AutoSubscribe: client.AutoSubscribeOff})
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := n.Invoke(ctx, 1, onoffdef.ToggleRequest{}, client.InvokeOptions{}); err != nil {
		fmt.Println(err)
		return
	}
}

// ExampleParsePairingCode decodes the two codes of the node package's
// example: the QR code carries the long discriminator, vendor and product,
// the 11-digit manual code the short discriminator alone.
func ExampleParsePairingCode() {
	for _, code := range []string{"MT:-24J0AFN00KA0648G00", "3497-011-2332"} {
		p, err := controller.ParsePairingCode(code)
		if err != nil {
			fmt.Println(err)
			continue
		}
		fmt.Printf("manual=%v passcode=%d discriminator=%d vendor=%#04x product=%#04x\n",
			p.Manual, p.Passcode, p.Discriminator, uint16(p.VendorID), p.ProductID)
	}
	// Output:
	// manual=false passcode=20202021 discriminator=3840 vendor=0xfff1 product=0x8001
	// manual=true passcode=20202021 discriminator=15 vendor=0x0000 product=0x0000
}
