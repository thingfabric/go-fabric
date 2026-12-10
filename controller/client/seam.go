// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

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
