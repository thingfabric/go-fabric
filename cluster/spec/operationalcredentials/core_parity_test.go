// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operationalcredentials_test

import (
	"testing"

	"thingfabric.dev/go-fabric/internal/failsafetest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestCoreServerMatchesDefinition holds the hand-written
// OperationalCredentials server of cluster/core (ADR 0013's skip list)
// against the generated definition: its cluster id, revision, lists and
// privileges (spectest.CheckHandWrittenServer) and its exported wire
// constants. The server is not built on the definition; the definition is
// the client role's typed view of the same cluster (ADR 0013, amendment
// of 2026-10-25).
func TestCoreServerMatchesDefinition(t *testing.T) {
	t.Parallel()
	srv, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: memstore.New(), SupportedFabrics: 5, FailSafe: failsafetest.Control(t)})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckHandWrittenServer(t, srv, operationalcredentials.Definition(versiontest.Profile()))
}
