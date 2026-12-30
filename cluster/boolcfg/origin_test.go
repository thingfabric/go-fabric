// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	bcdef "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestBooleanStateConfigurationWriteOrigins is the controller-write row of
// the origin audit of a server that delegates its writes to
// specserver.Server: the write of CurrentSensitivityLevel reaches the change
// listeners through the wrapper as the written attribute.
func TestBooleanStateConfigurationWriteOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()
		srv, err := boolcfg.New(boolcfg.Config{Version: versiontest.Profile(), Features: bcdef.FeatureSensitivityLevel, SupportedSensitivityLevels: 3})
		if err != nil {
			tb.Fatal(err)
		}
		return srv
	},
		spectest.Write(bcdef.AttrCurrentSensitivityLevel, uint64(2)),
	)
}
