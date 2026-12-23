// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package memstore_test

import (
	"testing"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
)

// TestStoreContract holds the store to the endpoint.Store contract
// (review #71).
func TestStoreContract(t *testing.T) {
	t.Parallel()
	endpointtest.RunStore(t, func(*testing.T) endpoint.Store { return memstore.New() })
}
