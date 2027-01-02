// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
)

// returned starts this release on the database a newer one wrote, which is in
// the directory previous, and pairs a third node there.
func returned(previous string) {
	path := outPath("controller.db")
	must(os.WriteFile(path, must1(os.ReadFile(filepath.Join(previous, "controller.db"))), 0o600))
	var exp controllerExpectation
	must(json.Unmarshal(must1(os.ReadFile(filepath.Join(previous, "expect.json"))), &exp))
	sec := controllerSecrets{}
	must(json.Unmarshal(must1(os.ReadFile(filepath.Join(previous, "keys.json"))), &sec))
	exp.Origin = originOf()
	t := &tb{}
	site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
	run := func(fn func(ctx context.Context) error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		must(site.Run(ctx, fn))
	}
	dev := site.AddDevice(fabrictest.Topology{
		Bridged: []node.Endpoint{newLamp("lamp:3")},
		Configure: func(c *node.Config) {
			c.ProductDescription.VendorID, c.ProductDescription.ProductID = 0xFFF1, 0x8001
			c.BasicInformation.NodeLabel, c.BasicInformation.SerialNumber = "Fixture attic", "FIXTURE-3"
		},
	})
	db := must1(controller.OpenDB(path))
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{Label: "Fixture controller", OTA: &controller.OTAConfig{}})
	cfg.DB = db
	configure(&cfg)
	var c *controller.Controller
	run(func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err })
	code := must1(setup.QRCode(setup.Payload{
		VendorID: 0xFFF1, ProductID: 0x8001, DiscoveryCaps: 1 << 2, Discriminator: dev.Discriminator(), Passcode: dev.Passcode(),
	}))
	var n *client.Node
	run(func(ctx context.Context) (err error) {
		if n, err = pair(ctx, c, code, controller.PairOptions{OnAttestationFailure: acceptAll()}); err != nil {
			return err
		}
		return site.Eventually(ctx, "the subscription", n.SubscriptionActive)
	})
	for _, known := range exp.Nodes {
		if known.ID == n.ID() {
			log.Fatalf("the new node took the id %s", known.ID)
		}
	}
	addr, _ := n.PeerAddress()
	light, ok := dev.EndpointOf("lamp:3")
	kept, hasCode := n.OnboardingCode()
	if !ok || !hasCode {
		log.Fatal("no light or no onboarding code")
	}
	exp.Nodes = append(exp.Nodes, controlledNode{
		ID: n.ID(), NodeID: uint64(addr.NodeID), Light: uint16(light), NodeLabel: "Fixture attic", SerialNumber: "FIXTURE-3",
	})
	sec.Codes[n.ID()] = kept.Code.Reveal()
	// What this release itself gave up is not the next update's loss.
	if was := exp.ConsentVersion; was != 0 {
		exp.ConsentVersion = 0
		if c.SoftwareUpdates().HasConsent(client.PeerAddress{FabricIndex: 1, NodeID: datatype.NodeID(exp.Nodes[0].NodeID)}, was) {
			exp.ConsentVersion = was
		}
	}
	log.Printf("%s serves %d nodes", exp.Origin.Tag, len(c.Nodes()))
	run(func(ctx context.Context) error { return c.Close(ctx) })
	must(db.Close())
	sec.Images, exp.Counters = map[string][]storedCluster{}, map[string]uint64{}
	for i := range exp.Nodes {
		exp.Nodes[i].Values = 0
	}
	collect(path, &exp, &sec)
	writeJSON("expect.json", exp)
	writeJSON("keys.json", sec)
	t.close()
	os.Exit(0)
}
