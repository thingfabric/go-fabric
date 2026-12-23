// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/node"
)

// OpenWindow opens a basic commissioning window on the device with its own
// passcode and discriminator ([Device.Passcode], [Device.Discriminator]),
// for timeout (0 is the node's default) — matter.js's
// DeviceCommissioner.allowBasicCommissioning
// (packages/protocol/src/protocol/DeviceCommissioner.ts:129-136 at
// effbe2151). A test calls it to commission a device a second time onto
// another controller's fabric. It is a local action ([Device.Act],
// node.Node.OpenBasicWindow); the window a controller opens over the wire is
// AdministratorCommissioning's.
func (d *Device) OpenWindow(ctx context.Context, timeout time.Duration) error {
	return d.Act(func(n *node.Node) error {
		return n.OpenBasicWindow(ctx, node.WindowCredentials{
			Discriminator: d.Discriminator(), Passcode: d.Passcode(),
			PBKDFIterations: DefaultPBKDFIterations, Salt: defaultSalt, Timeout: timeout,
		})
	})
}
