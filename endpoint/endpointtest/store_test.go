// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpointtest_test

import (
	"testing"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
)

// TestRunStore runs the contract against the in-memory store, every case
// and with a case skipped (review #71).
func TestRunStore(t *testing.T) {
	t.Parallel()
	open := func(*testing.T) endpoint.Store { return memstore.New() }
	t.Run("all", func(t *testing.T) {
		t.Parallel()
		endpointtest.RunStore(t, open)
	})
	t.Run("skip", func(t *testing.T) {
		t.Parallel()
		endpointtest.RunStore(t, open, "exhausted")
	})
}
