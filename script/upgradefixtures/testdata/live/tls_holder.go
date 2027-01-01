// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.51.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/datatype"
)

func useTLSEndpoint(ctx context.Context, m *tls.ClientManagement, fabric datatype.FabricIndex, id uint16) {
	must(m.MutateEndpointReferenceCount(ctx, "fixture", fabric, id, 2))
}
