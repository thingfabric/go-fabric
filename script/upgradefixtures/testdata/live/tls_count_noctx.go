// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.39.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/datatype"
)

func useTLSEndpoint(_ context.Context, m *tls.ClientManagement, fabric datatype.FabricIndex, id uint16) {
	must(m.MutateEndpointReferenceCount(fabric, id, 2))
}
