// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
)

// TestServersStateTheVersionsClusterRevision: every server the daemon
// serves, hand-written or generated, states the ClusterRevision of the
// daemon's Matter version. A server takes it from its definition, not yet
// from the version's profile (schema.VersionProfile), so this holds the two
// together.
func TestServersStateTheVersionsClusterRevision(t *testing.T) {
	t.Parallel()
	const attrClusterRevision = 0xFFFD
	version, err := daemonVersion.Profile()
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	n := testNode(t, newFleet(), filepath.Join(t.TempDir(), "daemon.db"))
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	clusters := map[uint32]bool{}
	for _, ep := range n.Bridge().Topology().Endpoints {
		for _, srv := range endpoint.ClusterServers(ep) {
			id := srv.MatterDescribe().ID
			want, ok := version.ClusterRevision(id)
			if !ok {
				continue // a test cluster (UnitTesting) the version does not have
			}
			clusters[uint32(id)] = true
			if got, _ := srv.MatterRead(ctx, attrClusterRevision); got != want {
				t.Errorf("endpoint %d cluster 0x%04X states revision %v, Matter %s has %d", ep.ID, id, got, daemonVersion, want)
			}
		}
	}
	if len(clusters) < 60 {
		t.Errorf("%d clusters read, want at least 60: the walk is broken", len(clusters))
	}
}
