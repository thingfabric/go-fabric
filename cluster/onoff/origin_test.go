// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package onoff_test

import (
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
)

// TestOnOffWriteOrigins is the controller-write rows of the OnOff
// server's origin audit: each writable attribute of the Lighting feature
// reaches the change listeners — the host's OnChanged — as the written
// attribute, from the write (Datasource.ts:1702-1708 at 2fc8945be).
func TestOnOffWriteOrigins(t *testing.T) {
	t.Parallel()
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()
		srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
		if err != nil {
			tb.Fatal(err)
		}
		return srv
	},
		spectest.Write(onoffdef.AttrOnTime, uint64(30)),
		spectest.Write(onoffdef.AttrOffWaitTime, uint64(30)),
		spectest.Write(onoffdef.AttrStartUpOnOff, uint64(1)),
	)
}
