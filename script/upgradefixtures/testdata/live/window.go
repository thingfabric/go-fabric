// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.22.2 v0.23.0 v0.24.0 v0.39.0 v0.45.0 v0.51.0

package main

import "thingfabric.dev/go-fabric/node"

func windowCredentials() node.WindowCredentials {
	return node.WindowCredentials{Discriminator: discriminator, Passcode: passcode, PBKDFIterations: 1000, Salt: pbkdfSalt}
}
