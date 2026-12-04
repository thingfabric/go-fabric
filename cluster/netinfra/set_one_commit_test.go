// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package netinfra_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/netinfra"
	tdir "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestThreadDirectorySetAttributesIsOneCommit: one host set of one attribute is one commit (F-db91886c-10).
func TestThreadDirectorySetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := netinfra.NewMemoryThreadNetworkStore(0)
	mustT(t, store.SaveNetwork(ctx, exPanID1, dataset1))
	mustT(t, store.SaveNetwork(ctx, exPanID2, dataset2))
	s, err := netinfra.NewThreadDirectory(ctx, netinfra.ThreadDirectoryConfig{Store: store, PreferredExtendedPanID: exPanID2})
	mustT(t, err)
	paritytest.SetIsOneCommit(t, "*netinfra.ThreadDirectoryServer", s, map[uint32]any{tdir.AttrPreferredExtendedPanId: exPanID1})
}
