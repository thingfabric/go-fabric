// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"path/filepath"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// TestRotateUniqueIDsIsPerNode (review #25, K4): Config.RotateUniqueIDs is
// a node's own setting, not the process's. Three nodes of one identity run
// in one process: the one without rotation serves the stable derived
// UniqueID and pins it, each rotating one serves another value of its own
// and pins nothing — and the same holds for a bridged endpoint's UniqueID.
func TestRotateUniqueIDsIsPerNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	type booted struct {
		n       *node.Node
		root    string
		bridged string
	}
	boot := func(rotate bool) booted {
		t.Helper()
		cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
		cfg.RotateUniqueIDs = rotate
		n := newNode(t, cfg)
		if err := n.Aggregator().Add(ctx, newPlug(t, "plug:a")); err != nil {
			t.Fatal(err)
		}
		if err := n.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return booted{n: n, root: n.UniqueID(), bridged: bridgedUniqueID(t, n, "plug:a")}
	}
	stable, rotatedA, rotatedB := boot(false), boot(true), boot(true)

	cfg := minimalConfig(nil)
	pd, bi := cfg.ProductDescription, cfg.BasicInformation
	if want := mattercore.DeriveUniqueID(pd.VendorID, pd.ProductID, bi.NodeLabel, bi.SerialNumber); stable.root != want {
		t.Errorf("node without rotation serves UniqueID %q, want the stable %q", stable.root, want)
	}
	for name, got := range map[string]booted{"first": rotatedA, "second": rotatedB} {
		if got.root == stable.root || got.bridged == stable.bridged {
			t.Errorf("%s rotating node serves the stable UniqueIDs (root %q, bridged %q)", name, got.root, got.bridged)
		}
		if len(got.root) != 32 || len(got.bridged) != 32 {
			t.Errorf("%s rotating node: UniqueIDs %q, %q, want 32 characters each", name, got.root, got.bridged)
		}
		if v, ok, err := got.n.Store().GetSetting(ctx, store.SettingUniqueID); err != nil || ok {
			t.Errorf("%s rotating node pinned %q (%v, %v), want nothing", name, v, ok, err)
		}
	}
	if rotatedA.root == rotatedB.root || rotatedA.bridged == rotatedB.bridged {
		t.Errorf("two rotating nodes share a salt: root %q, bridged %q", rotatedA.root, rotatedA.bridged)
	}
	if v, ok, err := stable.n.Store().GetSetting(ctx, store.SettingUniqueID); err != nil || !ok || v != stable.root {
		t.Errorf("node without rotation pinned %q (%v, %v), want %q", v, ok, err, stable.root)
	}
}

// bridgedUniqueID reads the BridgedDeviceBasicInformation UniqueID of the
// bridged endpoint with key on n's live topology.
func bridgedUniqueID(t *testing.T, n *node.Node, key string) string {
	t.Helper()
	topo := n.Bridge().Topology()
	if topo == nil {
		t.Fatal("no topology")
	}
	for _, ep := range topo.Bridged() {
		if ep.SourceKey == nil || ep.SourceKey.String() != key {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			if srv.MatterDescribe().ID != bdbidef.ClusterID {
				continue
			}
			v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), bdbidef.AttrUniqueId)
			if s, _ := v.(string); ok && s != "" {
				return s
			}
		}
	}
	t.Fatalf("no bridged UniqueID for %s", key)
	return ""
}
