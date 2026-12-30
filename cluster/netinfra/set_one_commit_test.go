// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package netinfra_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/netinfra"
	tdir "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestThreadDirectorySetAttributesIsOneCommit: one host set of one attribute is one commit.
func TestThreadDirectorySetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := netinfra.NewMemoryThreadNetworkStore(0)
	mustT(t, store.SaveNetwork(ctx, exPanID1, dataset1))
	mustT(t, store.SaveNetwork(ctx, exPanID2, dataset2))
	s, err := netinfra.NewThreadDirectory(ctx, netinfra.ThreadDirectoryConfig{Version: versiontest.Profile(), Store: store, PreferredExtendedPanID: exPanID2})
	mustT(t, err)
	paritytest.SetIsOneCommit(t, "*netinfra.ThreadDirectoryServer", s, map[datatype.AttributeID]any{tdir.AttrPreferredExtendedPanId: exPanID1})
}
