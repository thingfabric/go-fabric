// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command controller writes a controller's database with the release it is
// built on: the release's controller pairs two nodes of the same release on
// its in-memory network, subscribes them and stops.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"log/slog"
	"os"
	"time"

	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
)

func main() {
	log.SetFlags(log.Lshortfile)
	if os.Getenv("FIXTURE_PREVIOUS") != "" {
		returned(os.Getenv("FIXTURE_PREVIOUS"))
		return
	}
	path := outPath("controller.db")
	exp := controllerExpectation{Origin: originOf(), Counters: map[string]uint64{}}
	sec := controllerSecrets{Codes: map[string]string{}, ICDKeys: map[string][]byte{}, GroupKeys: map[string][][]byte{}, Images: map[string][]storedCluster{}}
	if variant() == "sealed" {
		sec.SealerKey = sealerKey
	}
	t := &tb{}
	site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
	run := func(fn func(ctx context.Context) error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		must(site.Run(ctx, fn))
	}
	devices := []*fabrictest.Device{
		site.AddDevice(fabrictest.Topology{
			Bridged: []node.Endpoint{newLamp("lamp:1")},
			Configure: func(c *node.Config) {
				c.ProductDescription.VendorID, c.ProductDescription.ProductID = 0xFFF1, 0x8001
				c.BasicInformation.NodeLabel, c.BasicInformation.SerialNumber = "Fixture hall", "FIXTURE-1"
			},
		}),
		site.AddDevice(fabrictest.Topology{
			Bridged: []node.Endpoint{newLamp("lamp:2")},
			Configure: func(c *node.Config) {
				c.ProductDescription.VendorID, c.ProductDescription.ProductID = 0xFFF1, 0x8001
				c.BasicInformation.NodeLabel, c.BasicInformation.SerialNumber = "Fixture cellar", "FIXTURE-2"
				c.Commissioning.Discriminator = 2000
				c.ICD = &node.ICDConfig{
					Mode: node.ICDModeLIT, ActiveModeThreshold: 5 * time.Second, IdleModeDuration: time.Hour,
					ActiveModeDuration: time.Second, MaximumCheckInBackoff: time.Hour,
					UserActiveModeTrigger: &node.ICDUserActiveModeTrigger{Hint: icddef.UserActiveModeTriggerPowerCycle},
				}
			},
		}),
	}

	db := must1(controller.OpenDB(path))
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{Label: "Fixture controller", OTA: &controller.OTAConfig{}})
	cfg.DB = db
	configure(&cfg)
	var c *controller.Controller
	run(func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err })
	var nodes []*client.Node
	for i, dev := range devices {
		code := must1(setup.QRCode(setup.Payload{
			VendorID: 0xFFF1, ProductID: 0x8001, DiscoveryCaps: 1 << 2, Discriminator: dev.Discriminator(), Passcode: dev.Passcode(),
		}))
		run(func(ctx context.Context) error {
			n, err := pair(ctx, c, code, controller.PairOptions{OnAttestationFailure: acceptAll()})
			if err != nil {
				return err
			}
			nodes = append(nodes, n)
			return site.Eventually(ctx, "the subscription", n.SubscriptionActive)
		})
		n := nodes[i]
		addr, _ := n.PeerAddress()
		light, ok := dev.EndpointOf(fmt.Sprintf("lamp:%d", i+1))
		if !ok {
			log.Fatal("no light")
		}
		exp.Nodes = append(exp.Nodes, controlledNode{
			ID: n.ID(), NodeID: uint64(addr.NodeID), Disabled: i == 1, Light: uint16(light),
			NodeLabel: []string{"Fixture hall", "Fixture cellar"}[i], SerialNumber: fmt.Sprintf("FIXTURE-%d", i+1),
		})
	}
	run(func(ctx context.Context) error {
		if err := nodes[1].ICD().Register(ctx, client.ICDRegisterOptions{}); err != nil {
			exp.LeftOut = append(exp.LeftOut, "ICD registration: "+err.Error())
			return nil
		}
		reg, ok := nodes[1].ICD().Registration()
		if !ok {
			return fmt.Errorf("no registration")
		}
		exp.Nodes[1].ICD, sec.ICDKeys[nodes[1].ID()] = true, reg.Key
		return nil
	})
	run(func(ctx context.Context) error { extras(ctx, c, nodes, &exp, &sec); return nil })
	run(func(ctx context.Context) error { return nodes[1].Disable(ctx) })
	if !nodes[1].Disabled() {
		log.Fatal("the node is not disabled")
	}
	run(func(ctx context.Context) error { return c.Close(ctx) })
	must(db.Close())
	collect(path, &exp, &sec)
	writeJSON("expect.json", exp)
	writeJSON("keys.json", sec)
	t.close()
	os.Exit(0)
}

func endpointKey(key string) device.SourceKey { return device.StringKey(key) }

func openDB(path string) *sql.DB { return must1(controller.OpenDB(path)) }
