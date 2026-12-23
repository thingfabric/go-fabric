// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package nodeseam carries the one-way seam to a node's configuration
// that is not public API: the module's tests set the TESTING ONLY
// SpecificationVersion a node reports (phase 32).
//
// Direction of the edge: package node installs [UseSpecificationVersion]
// from its init; the module's tests read it.
package nodeseam

// UseSpecificationVersion is func(*node.Config, uint32), in form V: this
// package must not import node (node imports it to install the hook), so
// the hook is held as any and the consumer asserts its function type once,
// at its own package initialisation. It makes the node built from the
// config report version as its BasicInformation SpecificationVersion
// instead of the release the module implements. TESTING ONLY: a test
// stands in for a node of an older release, as matter.js's IcdClientTest
// sets basicInformation.specificationVersion (IcdClientTest.ts:567-582 at
// effbe2151). The config must not be nil. Set by node's init; nil until
// that package is linked.
var UseSpecificationVersion any
