// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package clientseam carries the one-way seam through which the tests of
// the controller's other packages load a client node as a store holds it,
// without the registry a node otherwise exists only in (go-fabric#169).
//
// The seam is for tests only, though it ships in every binary that links
// controller/client: controller/client installs LoadNode from its init,
// and no production path calls it. It sits under controller/internal, so
// only the controller's own packages can import it, and no host can build
// a node beside a registry.
//
// This package must not import controller/client (that package imports
// it), so the hook is held as any and carries its function type in its
// comment; [Load] is the one place that asserts that type.
package clientseam

import (
	"context"
	"fmt"
)

// LoadNode is func(ctx context.Context, id string, st client.Store)
// (*client.Node, error): node id as st holds it, loaded without a
// registry — no owner, no ICD client, no peer or interaction, the default
// image quota. Set by controller/client's init; for tests only.
var LoadNode any

// Load calls [LoadNode] as func(context.Context, string, S) (N, error) —
// a test passes st as a client.Store and names *client.Node as N. A
// LoadNode of another type is an error naming both types, so a signature
// change fails here with one message rather than as a panic in each
// caller.
func Load[N, S any](ctx context.Context, id string, st S) (N, error) {
	f, ok := LoadNode.(func(context.Context, string, S) (N, error))
	if !ok {
		var zero N
		return zero, fmt.Errorf("clientseam: LoadNode is %T, want func(context.Context, string, %T) (%T, error)", LoadNode, st, zero)
	}
	return f(ctx, id, st)
}
