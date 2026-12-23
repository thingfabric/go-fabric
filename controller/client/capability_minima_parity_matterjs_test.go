// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client_test

import (
	"testing"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/node"
)

// TestPathLimitsParity: a commissioned peer's requests are measured against
// the CapabilityMinima of its BasicInformation, as matter.js's peer limits are
// (packages/protocol/src/peer/Peer.ts:239-249,
// packages/protocol/src/peer/PeerExchangeProvider.ts:35-41 at effbe2151).
func TestPathLimitsParity(t *testing.T) {
	t.Parallel()
	cp := newClientPair(t, clientPairOptions{configure: func(c *node.Config) {
		c.CapabilityMinima = node.CapabilityMinimaStruct{ReadPathsSupported: 12, SubscribePathsSupported: 5}
	}})
	got, err := client.PeerLimits(cp.node)
	if err != nil {
		t.Fatal(err)
	}
	if got.ReadPaths != 12 || got.SubscribePaths != 5 {
		t.Fatalf("read %d, subscribe %d paths; the peer states 12 and 5", got.ReadPaths, got.SubscribePaths)
	}
}
