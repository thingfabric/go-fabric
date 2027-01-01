// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.8.4

package main

import (
	"context"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

type storePort = *store.Store

func endpointKey(key string) endpoint.SourceKey { return endpoint.StringKey(key) }

func writeICD(context.Context, storePort, *expectation, *secrets) {} // the release has no ICD records

func newNode(_ context.Context, cfg node.Config) *node.Node { return must1(node.New(cfg)) }

func windowCredentials() node.WindowCredentials {
	return node.WindowCredentials{Discriminator: discriminator, Passcode: passcode, Iterations: 1000, Salt: pbkdfSalt}
}
