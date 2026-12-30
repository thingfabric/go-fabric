// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	basicinfodef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestServersStateTheVersionsClusterRevision: at every version the daemon can
// be started at, every server it serves, hand-written or generated, states
// the ClusterRevision of that version.
func TestServersStateTheVersionsClusterRevision(t *testing.T) {
	t.Parallel()
	const attrClusterRevision = 0xFFFD
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, v := range surface.Versions() {
		t.Run(string(v.Version), func(t *testing.T) {
			t.Parallel()
			version := matterProfile(v.Version)
			n := testNode(t, newFleet(surface.Policies{Version: v.Version}), filepath.Join(t.TempDir(), "daemon.db"))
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
						t.Errorf("endpoint %d cluster 0x%04X states revision %v, Matter %s has %d", ep.ID, id, got, v.Version, want)
					}
				}
			}
			if len(clusters) < 60 {
				t.Errorf("%d clusters read, want at least 60: the walk is broken", len(clusters))
			}
		})
	}
}

// TestMatterVersionFlag: the version the operator names is the policies', the
// node's and every device's; a missing or unknown one stops the daemon with
// the flag and the versions the module serves.
func TestMatterVersionFlag(t *testing.T) {
	t.Parallel()
	for _, v := range surface.Versions() {
		p, err := surfacePolicies(flags{matterVersion: " " + string(v.Version) + " "})
		if err != nil || p.Version != v.Version {
			t.Errorf("--matter-version %s: %q, %v", v.Version, p.Version, err)
		}
	}
	for _, v := range []string{"", "1.5", "1.6.1"} {
		_, err := surfacePolicies(flags{matterVersion: v})
		if err == nil || !strings.HasPrefix(err.Error(), "--matter-version: ") || !strings.Contains(err.Error(), versionList()) {
			t.Errorf("--matter-version %q: %v, want a refusal naming the flag and %s", v, err, versionList())
		}
	}
}

// TestFleetServesAnotherVersionOverItsStore: the whole fleet on one store at
// 1.6, at 1.7 and at 1.6 again. Every endpoint keeps its number, no endpoint
// comes or goes, the root states the version's revisions and
// ConfigurationVersion rises with each change, and not with a start at the
// same version.
func TestFleetServesAnotherVersionOverItsStore(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	path := filepath.Join(t.TempDir(), "daemon.db")
	read := func(n *node.Node, id datatype.AttributeID) uint32 {
		t.Helper()
		v, ok := n.Root().BasicInformation.MatterRead(ctx, id)
		if !ok {
			t.Fatalf("BasicInformation serves no attribute 0x%04X", id)
		}
		if r, ok := v.(uint16); ok {
			return uint32(r)
		}
		return v.(uint32)
	}
	var numbers map[string]datatype.EndpointNumber
	last := uint32(0)
	for i, step := range []struct {
		version surface.Version
		raised  bool
	}{{surface.Matter16, false}, {surface.Matter16, false}, {surface.Matter17, true}, {surface.Matter17, false}, {surface.Matter16, true}} {
		n := testNode(t, newFleet(surface.Policies{Version: step.version}), path)
		if err := n.Start(t.Context()); err != nil {
			t.Fatalf("start %d at %s: %v", i, step.version, err)
		}
		got := map[string]datatype.EndpointNumber{}
		for _, ep := range n.Bridge().Topology().Endpoints {
			if ep.SourceKey != nil {
				got[ep.SourceKey.String()] = ep.ID
			}
		}
		if numbers == nil {
			numbers = got
		}
		if len(got) < 40 || !maps.Equal(got, numbers) {
			t.Errorf("start %d at %s: endpoints %v, want those of the first start, %v", i, step.version, got, numbers)
		}
		want := matterProfile(step.version)
		if spec, dm := read(n, basicinfodef.AttrSpecificationVersion), read(n, basicinfodef.AttrDataModelRevision); spec != want.SpecificationVersion() || dm != uint32(want.DataModelRevision()) {
			t.Errorf("start %d at %s: SpecificationVersion 0x%08X and DataModelRevision %d, want 0x%08X and %d", i, step.version, spec, dm, want.SpecificationVersion(), want.DataModelRevision())
		}
		now := read(n, basicinfodef.AttrConfigurationVersion)
		if i > 0 && (now > last) != step.raised {
			t.Errorf("start %d at %s: ConfigurationVersion %d after %d, want it raised: %t", i, step.version, now, last, step.raised)
		}
		last = now
		if err := n.Stop(ctx); err != nil {
			t.Fatalf("stop %d at %s: %v", i, step.version, err)
		}
	}
}
