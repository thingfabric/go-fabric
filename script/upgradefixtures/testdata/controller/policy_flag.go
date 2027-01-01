// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.13.0 v0.23.0 v0.36.1 v0.37.0 v0.45.0

package main

import "thingfabric.dev/go-fabric/controller/attestation"

func acceptAll() attestation.Policy {
	accept := true
	return attestation.Policy{OnFailure: &accept}
}
