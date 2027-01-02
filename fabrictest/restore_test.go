// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// TestRestoredStoresServe: a node and a controller that go on with restored copies
// of their stores reach each other as before, and a device the node lost with the
// copy does not leave its endpoint number to another one.
func TestRestoredStoresServe(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	dir := t.TempDir()
	nodeDB, controllerDB := filepath.Join(dir, "node.db"), filepath.Join(dir, "controller.db")
	nodeCopy, controllerCopy := nodeDB+".snapshot", controllerDB+".snapshot"
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	run := func(what string, fn func(ctx context.Context) error) {
		t.Helper()
		if err := site.Run(ctx, fn); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	nodeCfg := daemonConfig()
	nodeCfg.Store = node.StorePath{Path: nodeDB}
	dev := site.AddNode(nodeCfg)
	// add adds the devices of keys and returns the numbers they serve under.
	add := func(keys ...string) map[datatype.EndpointNumber]string {
		t.Helper()
		numbers := map[datatype.EndpointNumber]string{}
		for _, key := range keys {
			plug, err := device.NewOnOffPlugInUnit(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey(key), Name: key})
			if err != nil {
				t.Fatal(err)
			}
			if err := dev.Act(func(n *node.Node) error { return n.Aggregator().Add(ctx, plug) }); err != nil {
				t.Fatal(err)
			}
			id, ok := plug.EndpointNumber()
			if !ok {
				t.Fatalf("%s is not served", key)
			}
			numbers[id] = key
		}
		return numbers
	}
	add("old")

	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	db, err := controller.OpenDB(controllerDB)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DB = db
	var c *controller.Controller
	run("controller", func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err })
	code, err := setup.ManualCode(dev.Discriminator(), dev.Passcode())
	if err != nil {
		t.Fatal(err)
	}
	run("pair", func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.AcceptUnjudged}})
		return err
	})

	run("snapshot of the controller", func(ctx context.Context) error { return c.SnapshotStore(ctx, controllerCopy) })
	if err := dev.Act(func(n *node.Node) error { return n.SnapshotStore(ctx, nodeCopy) }); err != nil {
		t.Fatal(err)
	}
	before := add("door", "light")

	run("close the controller", func(ctx context.Context) error { return c.Close(ctx) })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := dev.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	for snapshot, path := range map[string]string{nodeCopy: nodeDB, controllerCopy: controllerDB} {
		if err := store.Restore(ctx, snapshot, path); err != nil {
			t.Fatal(err)
		}
	}
	if err := dev.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for id, key := range add("old", "light", "door") {
		if had, ok := before[id]; ok && had != key {
			t.Errorf("endpoint %d is %s, and was %s before the restore", id, key, had)
		}
	}
	if db, err = controller.OpenDB(controllerDB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg = site.ControllerConfig(fabrictest.ControllerOptions{}) // the closed one took its listener along
	cfg.DB = db
	run("controller on the restored store", func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err })
	defer run("close", func(ctx context.Context) error { return c.Close(ctx) })
	nodes := c.Nodes()
	if len(nodes) != 1 {
		t.Fatalf("%d nodes, want the paired one", len(nodes))
	}
	run("read", func(ctx context.Context) error {
		rep, err := nodes[0].Read(ctx, client.ReadRequest{Attributes: []client.AttributePath{client.AttributeAt(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)}})
		if err != nil {
			return err
		}
		if v, _ := rep.Value(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel); v.El.String != "the daemon" {
			t.Errorf("NodeLabel %q", v.El.String)
		}
		return nil
	})
}
