// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command quickstart-device is the smallest Matter bridge on go-fabric: one
// on/off light under the node's Aggregator, its state in one SQLite file,
// advertised over DNS-SD. It names the facade only — node, device,
// contract and the light's cluster definition; the node opens the store
// and builds its own advertiser. docs/getting-started/device.md walks
// through it. It pairs with the CSA test identity and is not a product.
package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"syscall"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/node"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	// The zero Network listens on port 5540 and advertises over DNS-SD: a nil
	// Network.MDNS is the node's own mDNS responder, which answers
	// every commissioner's discriminator browse.
	n, err := newNode(ctx, "quickstart-device.db", node.Network{})
	if err != nil {
		return err
	}
	payload, err := n.SetupPayload()
	if err != nil {
		_ = n.Stop(context.WithoutCancel(ctx))
		return err
	}
	fmt.Printf("QR code: %s\nManual code: %s\n", payload.QR, payload.Manual)
	return n.Run(ctx) // Start, wait for ctx, Stop
}

// randomSalt is a SPAKE2+ salt drawn at random at each start, never a
// constant every copy of this example shares: the salt reaches a
// commissioner inside PASE only, so nothing needs it kept.
func randomSalt() []byte {
	salt := make([]byte, node.PBKDFSaltMax)
	_, _ = rand.Read(salt) // crypto/rand.Read does not fail
	return salt
}

// policies name the Matter version; the node and each of its devices take
// the same value.
var policies = node.SurfacePolicies{Version: node.Matter16}

// newNode builds the node on the SQLite file at path — the node opens it
// (foreign keys on, a new file created 0600), applies the schemas and
// closes it on Stop — and adds the light, unstarted.
func newNode(ctx context.Context, path string, network node.Network) (*node.Node, error) {
	n, err := node.New(ctx, node.Config{
		Surface: policies,
		Network: network,
		Commissioning: node.Commissioning{ // change the passcode and discriminator for anything real
			Passcode: 20202021, Discriminator: 3840,
			PBKDFIterations: 1000, Salt: randomSalt(),
		},
		ProductDescription: node.ProductDescription{VendorID: 0xFFF1, ProductID: 0x8001}, // CSA test vendor
		BasicInformation: node.BasicInformation{
			VendorName: "quickstart", ProductName: "quickstart-device",
			NodeLabel: "Quickstart bridge", SerialNumber: "QUICKSTART-0001",
		},
		Store: node.StorePath{Path: path},
	})
	if err != nil {
		return nil, err
	}
	light, err := device.NewOnOffLight(ctx, device.Options{StableKey: device.StringKey("light-1"), Name: "Desk lamp", Surface: policies})
	if err == nil {
		light.OnOff().OnChanged(func(ctx context.Context, s onoffdef.State, c contract.Change) {
			if slices.Contains(c.Attributes, onoffdef.AttrOnOff) {
				slog.Info("light", slog.Bool("on", s.OnOff)) // drive the real lamp here
			}
		})
		err = n.Aggregator().Add(ctx, light)
	}
	if err != nil {
		_ = n.Stop(context.WithoutCancel(ctx))
		return nil, err
	}
	return n, nil
}
