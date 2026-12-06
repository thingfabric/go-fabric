// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package nodeseam carries the one-way seam to a node's configuration
// that is not public API: the module's tests set the TESTING ONLY
// SpecificationVersion a node reports (phase 32).
//
// Direction of the edge: package node installs [UseSpecificationVersion]
// from its init; the module's tests read it.
package nodeseam

// UseSpecificationVersion makes the node built from cfg (a *node.Config)
// report version as its BasicInformation SpecificationVersion instead of
// the release the module implements. TESTING ONLY: a test stands in for a
// node of an older release, as matter.js's IcdClientTest sets
// basicInformation.specificationVersion (IcdClientTest.ts:567-582 at
// db91886c). Reports false when cfg is not a *node.Config.
var UseSpecificationVersion func(cfg any, version uint32) bool
