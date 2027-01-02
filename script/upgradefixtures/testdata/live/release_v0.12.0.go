// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.12.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/node"
)

func newNode(_ context.Context, cfg node.Config) *node.Node { return must1(node.New(cfg)) }

func windowCredentials() node.WindowCredentials {
	return node.WindowCredentials{Discriminator: discriminator, Passcode: passcode, Iterations: 1000, Salt: pbkdfSalt}
}
