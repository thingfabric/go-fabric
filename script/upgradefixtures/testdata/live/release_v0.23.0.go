// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.23.0 v0.24.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
)

func openNode(ctx context.Context, path, listen string) *node.Node {
	cfg := nodeConfig()
	cfg.Store = node.Store{Path: path, Sealer: sealer()}
	cfg.Advertiser = mdns.NewNoop()
	cfg.Network = node.Network{Listen: listen, PreferIPv4: true}
	return must1(node.New(ctx, cfg))
}

func stopNode(ctx context.Context, n *node.Node) { must(n.Stop(ctx)) }

func rollback(ctx context.Context, st storePort, index uint8) { must1(st.RollbackFabric(ctx, index)) }
