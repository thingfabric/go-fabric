// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// wildcardPaths returns n copies of the all-wildcard attribute path.
func wildcardPaths(n int) []ConcreteAttributePath {
	return make([]ConcreteAttributePath, n)
}

// TestValidateReadPaths_PathsExhaustedAboveCeiling pins the hard
// acceptance ceiling on paths in one read / subscribe interaction:
// matter.js InteractionServer.ts:93-94 MAX_READ_PATHS /
// MAX_SUBSCRIBE_PATHS = 10 000, rejected with PathsExhausted at
// :375-381 and :645-651 at 2fc8945be. Attribute and event paths count together.
func TestValidateReadPaths_PathsExhaustedAboveCeiling(t *testing.T) {
	t.Parallel()
	if got := ValidateReadPaths(wildcardPaths(MaxReadPaths), nil); got != contract.StatusSuccess {
		t.Errorf("exactly %d attribute paths: status %v, want Success", MaxReadPaths, got)
	}
	if got := ValidateReadPaths(wildcardPaths(MaxReadPaths+1), nil); got != contract.StatusPathsExhausted {
		t.Errorf("%d attribute paths: status %v, want PathsExhausted", MaxReadPaths+1, got)
	}
	events := make([]ConcreteEventPath, 1)
	if got := ValidateReadPaths(wildcardPaths(MaxReadPaths), events); got != contract.StatusPathsExhausted {
		t.Errorf("%d attribute + 1 event paths: status %v, want PathsExhausted (the ceiling counts both kinds)", MaxReadPaths, got)
	}
}

// TestValidateReadPaths_IllegalPathWinsOverCeiling pins the check order
// matter.js uses for a Read: validateReadPaths runs before the path count
// (packages/node/src/node/server/InteractionServer.ts:373, then :375-381
// at 2fc8945be), so an illegal path is still InvalidAction even inside an
// oversized request. A Subscribe counts first
// (bridge's TestSubscribeCountsItsPathsBeforeValidatingThem).
func TestValidateReadPaths_IllegalPathWinsOverCeiling(t *testing.T) {
	t.Parallel()
	paths := wildcardPaths(MaxReadPaths + 1)
	paths[0] = ConcreteAttributePath{HasAttribute: true, Attribute: 0x0000} // wildcard cluster + concrete non-global attribute
	if got := ValidateReadPaths(paths, nil); got != contract.StatusInvalidAction {
		t.Errorf("status %v, want InvalidAction", got)
	}
}

// countingDispatcher answers every path with one result and counts the
// Read calls it served.
type countingDispatcher struct {
	fakeDispatcher
	reads int
}

// Version implements [im.Dispatcher].
func (*countingDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *countingDispatcher) Read(ctx context.Context, subject contract.Subject, p ConcreteAttributePath) []ReadResult {
	d.reads++
	return d.fakeDispatcher.Read(ctx, subject, p)
}

// TestHandleReadRequest_IdenticalPathsAreReadOnce pins that a request
// repeating the same AttributePathIB does not expand it again: the
// repeated path yields the very same results, so reading it once bounds
// the materialised report by the node's own attribute count instead of
// by how many times a peer can fit the path into one datagram.
func TestHandleReadRequest_IdenticalPathsAreReadOnce(t *testing.T) {
	t.Parallel()
	d := &countingDispatcher{readVal: AttributeValue{Value: true}}
	req := ReadRequest{AttributeRequests: wildcardPaths(50)}
	rd := HandleReadRequest(unchecked(), d, contract.SubjectOf(unchecked()), req)
	if d.reads != 1 {
		t.Errorf("dispatcher.Read called %d times for 50 identical paths, want 1", d.reads)
	}
	if len(rd.Reports) != 1 {
		t.Errorf("report carries %d entries for 50 identical paths, want 1", len(rd.Reports))
	}
}

// TestDedupAttributePaths_KeepsOrderAndDistinctPaths pins the helper's
// contract: first occurrence wins, order is preserved, and paths that
// differ in a field the expansion uses (including which fields are
// wildcards) stay.
func TestDedupAttributePaths_KeepsOrderAndDistinctPaths(t *testing.T) {
	t.Parallel()
	a := ConcreteAttributePath{HasEndpoint: true, Endpoint: 1, HasCluster: true, Cluster: 6}
	b := ConcreteAttributePath{HasEndpoint: true, Endpoint: 1, HasCluster: true, Cluster: 6, HasAttribute: true} // attribute 0 named, not wildcard
	c := ConcreteAttributePath{}
	got := DedupAttributePaths([]ConcreteAttributePath{a, c, a, b, c, b})
	want := []ConcreteAttributePath{a, c, b}
	if len(got) != len(want) {
		t.Fatalf("got %d paths, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("path %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestDedupAttributePaths_ComparesTheFieldsTheExpansionUses: a path that
// differs from an earlier one only in a field its expansion does not look
// at is the same path; one whose flags apply is another.
func TestDedupAttributePaths_ComparesTheFieldsTheExpansionUses(t *testing.T) {
	t.Parallel()
	concrete := ConcreteAttributePath{HasEndpoint: true, Endpoint: 1, HasCluster: true, Cluster: 6, HasAttribute: true}
	indexed, flagged := concrete, concrete
	indexed.HasListIndex, indexed.ListIndex = true, 3
	flagged.WildcardPathFlags = WildcardSkipRootNode
	wildcard := ConcreteAttributePath{HasCluster: true, Cluster: 6}
	versioned, skipping := wildcard, wildcard
	versioned.HasWildcardFilterConfigurationVersion, versioned.WildcardFilterConfigurationVersion = true, 9
	skipping.WildcardPathFlags = WildcardSkipRootNode
	got := DedupAttributePaths([]ConcreteAttributePath{concrete, indexed, flagged, wildcard, versioned, skipping})
	if want := []ConcreteAttributePath{concrete, wildcard, skipping}; !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
