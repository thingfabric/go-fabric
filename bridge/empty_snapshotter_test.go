// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// The empty-fleet snapshotter itself lives in
// [thingfabric.dev/go-fabric/endpoint/endpointtest]; this name stays in
// `package bridge` so the tests in this directory and in `package
// bridge_test` keep reaching it unqualified, and so the [Snapshotter]
// conversion is written once.

import (
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
)

// NewEmptySnapshotter returns a [Snapshotter] over an empty fleet — root
// plus aggregator, no bridged endpoints.
func NewEmptySnapshotter() Snapshotter {
	return endpointtest.NewEmptySnapshotter()
}
