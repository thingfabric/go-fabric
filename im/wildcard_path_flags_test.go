// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// versionedNode answers the read of ConfigurationVersion with value.
type versionedNode struct {
	Dispatcher
	value  any
	status contract.Status
}

func (n versionedNode) Read(context.Context, contract.Subject, ConcreteAttributePath) []ReadResult {
	return []ReadResult{{Status: n.status, Value: AttributeValue{Value: n.value}}}
}

// TestWildcardFilterGoesByTheConfigurationVersion: the flags of a path made for
// an older ConfigurationVersion than the node's leave nothing out; those of the
// same version or a later one do, and so do those of a node whose version is not
// read.
func TestWildcardFilterGoesByTheConfigurationVersion(t *testing.T) {
	t.Parallel()
	path := ConcreteAttributePath{WildcardPathFlags: WildcardSkipRootNode, HasWildcardFilterConfigurationVersion: true, WildcardFilterConfigurationVersion: 2}
	for name, tc := range map[string]struct {
		node  versionedNode
		skips bool
	}{
		"an older version":         {versionedNode{value: uint32(1)}, true},
		"the same version":         {versionedNode{value: uint32(2)}, true},
		"changed since":            {versionedNode{value: uint32(3)}, false},
		"the highest version":      {versionedNode{value: ^uint32(0)}, false},
		"the read is refused":      {versionedNode{value: uint32(3), status: contract.StatusFailure}, true},
		"no version for an answer": {versionedNode{value: "3"}, true},
	} {
		if got := WildcardPathFlagsSkip(t.Context(), tc.node, contract.Subject{}, path, ConcreteAttributePath{}); got != tc.skips {
			t.Errorf("%s: the root endpoint's path is skipped %v, want %v", name, got, tc.skips)
		}
	}
}
