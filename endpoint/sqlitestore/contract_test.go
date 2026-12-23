// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlitestore_test

import (
	"testing"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
)

// TestStoreContract holds the store to the endpoint.Store contract
// (review #71). The "exhausted" case is TestFullTableIsExhausted's, which
// fills the range in one statement: through the port its 65533 upserts take
// over 30 s on a file, minutes under -race.
func TestStoreContract(t *testing.T) {
	t.Parallel()
	endpointtest.RunStore(t, func(t *testing.T) endpoint.Store {
		t.Helper()
		return newStore(t)
	}, "exhausted")
}
