// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package clientseam carries the one-way seam through which the tests of
// the controller's other packages load a client node as a store holds it,
// without the registry a node otherwise exists only in (go-fabric#169).
//
// Direction of the edge: package controller/client installs LoadNode from
// its init; a test asserts its function type where it calls it. The seam
// sits under controller/internal, so only the controller's own packages
// can import it, and no host can build a node beside a registry.
//
// This package must not import controller/client (that package imports
// it), so the hook is held as any and carries its function type in its
// comment.
package clientseam

// LoadNode is func(ctx context.Context, id string, st client.Store)
// (*client.Node, error): node id as st holds it, loaded without a
// registry — no owner, no ICD client, no peer or interaction, the default
// image quota. Set by controller/client's init.
var LoadNode any
