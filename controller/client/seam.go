// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"

	"thingfabric.dev/go-fabric/controller/internal/clientseam"
)

// The package's seam for the controller's other packages' tests
// (controller/internal/clientseam): it ships in the binary, but only tests
// call it.
func init() {
	clientseam.LoadNode = func(ctx context.Context, id string, st Store) (*Node, error) {
		return newNode(ctx, nodeSpec{ID: id, Store: st})
	}
}
