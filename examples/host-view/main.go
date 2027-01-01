// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command host-view is a Matter bridge as a host sees go-fabric: two
// devices declared once, a node, the changes a controller makes told
// apart from the host's own. docs/guides/host-view.md explains every
// line. It pairs with the CSA test identity and is not a product.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"thingfabric.dev/go-fabric/cluster/spec"
	booleanstatedef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/node"
)

// key is the host's stable key of a device: the device keeps its endpoint
// number under it across restarts.
type key string

func (k key) String() string { return string(k) }

// policies name the Matter version; the node and each of its devices take
// the same value.
var policies = node.SurfacePolicies{Version: node.Matter16}

// bridge is the host's two devices.
type bridge struct {
	light *device.DimmableLight
	door  *device.ContactSensor
}

// newBridge declares the devices. switched hears every change of the
// light's OnOff that a controller made — not the host's own.
func newBridge(ctx context.Context, switched func(on bool)) (*bridge, error) {
	light, err := device.NewDimmableLight(ctx, device.Options{StableKey: key("light"), Name: "Kitchen light", Surface: policies},
		onoffdef.Declare{Initial: onoffdef.Patch{OnOff: new(false)}},
		levelcontroldef.Declare{Initial: levelcontroldef.Patch{CurrentLevel: new(spec.ValueOf(uint8(128)))}})
	if err != nil {
		return nil, err
	}
	door, err := device.NewContactSensor(ctx, device.Options{StableKey: key("door"), Name: "Front door", Surface: policies},
		booleanstatedef.Declare{Initial: booleanstatedef.Patch{StateValue: new(true)}})
	if err != nil {
		return nil, err
	}
	light.OnOff().OnChanged(func(ctx context.Context, s onoffdef.State, c contract.Change) {
		if c.Origin != contract.OriginHostSet {
			switched(s.OnOff) // drive the real lamp here
		}
	})
	return &bridge{light: light, door: door}, nil
}

// doorMoved reports the door sensor's new state: the host's own change.
func (b *bridge) doorMoved(ctx context.Context, closed bool) error {
	return b.door.BooleanState().Set(ctx, booleanstatedef.Patch{StateValue: &closed})
}

// newNode builds the node with both devices under its Aggregator.
func newNode(ctx context.Context, cfg node.Config, b *bridge) (*node.Node, error) {
	n, err := node.New(ctx, cfg)
	if err != nil {
		return nil, err
	}
	for _, d := range []node.Endpoint{b.light, b.door} {
		if err := n.Aggregator().Add(ctx, d); err != nil {
			_ = n.Stop(context.WithoutCancel(ctx))
			return nil, err
		}
	}
	return n, nil
}

// randomSalt is a SPAKE2+ salt drawn at random at each start, never a
// constant every copy of this example shares: the salt reaches a
// commissioner inside PASE only, so nothing needs it kept.
func randomSalt() []byte {
	salt := make([]byte, node.PBKDFSaltMax)
	_, _ = rand.Read(salt) // crypto/rand.Read does not fail
	return salt
}

// config is the node's identity and its SQLite file; change the
// commissioning values for anything real.
func config(path string) node.Config {
	return node.Config{
		Surface: policies,
		Commissioning: node.Commissioning{
			Passcode: 20202021, Discriminator: 3840,
			PBKDFIterations: 1000, Salt: randomSalt(),
		},
		ProductDescription: node.ProductDescription{VendorID: 0xFFF1, ProductID: 0x8002}, // CSA test vendor
		BasicInformation: node.BasicInformation{
			VendorName: "host-view", ProductName: "host-view",
			NodeLabel: "Host view bridge", SerialNumber: "HOSTVIEW-0001",
		},
		Store: node.StorePath{Path: path},
	}
}

func run(ctx context.Context) error {
	b, err := newBridge(ctx, func(on bool) { slog.Info("a controller switched the light", slog.Bool("on", on)) })
	if err != nil {
		return err
	}
	n, err := newNode(ctx, config("host-view.db"), b)
	if err != nil {
		return err
	}
	if err := n.Start(ctx); err != nil {
		if !errors.Is(err, node.ErrStartIncomplete) {
			_ = n.Stop(context.WithoutCancel(ctx)) // a failed Start leaves the node startable and its store open
			return err
		}
		// The node runs, but steps failed closed (a fabric's identity, the
		// group send socket, …): this host serves degraded and says so.
		slog.Warn("start incomplete", slog.Any("err", err))
	}
	devices := n.Topology().Devices
	for i := range devices {
		slog.Info("bridged", slog.String("name", devices[i].Name), slog.Int("endpoint", int(devices[i].Endpoint)))
	}
	if err := errors.Join(b.light.Rename(ctx, "Kitchen ceiling"), b.door.SetReachable(ctx, true)); err != nil {
		slog.Warn("host statement", slog.Any("err", err))
	}
	if err := b.doorMoved(ctx, false); err != nil {
		slog.Warn("door", slog.Any("err", err))
	}
	payload, err := n.SetupPayload()
	if err != nil {
		_ = n.Stop(context.WithoutCancel(ctx))
		return err
	}
	fmt.Printf("QR code: %s\nManual code: %s\n", payload.QR, payload.Manual)
	// Run finds the node started: it waits for ctx and stops it within 5 s.
	return n.Run(ctx)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
