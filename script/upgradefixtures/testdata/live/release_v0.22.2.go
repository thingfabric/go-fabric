// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.22.2

package main

import (
	"context"

	"thingfabric.dev/go-fabric/node"
)

func newNode(ctx context.Context, cfg node.Config) *node.Node { return must1(node.New(ctx, cfg)) }
