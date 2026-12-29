// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl_test

import (
	"context"
	"log/slog"
	"net"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"thingfabric.dev/go-fabric/controller/dcl"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

func init() { dcl.SetHarnessNode(startNode) }

// startNode starts a node.Node on loopback with chain (nil: the CSA test
// chain) for the commission tests of commission_test.go.
func startNode(t *testing.T, chain *secattestation.Chain) *net.UDPAddr {
	t.Helper()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	n, err := node.New(context.Background(), node.Config{
		Surface:            surface.Policies{Version: surface.Matter16},
		Network:            node.Network{Listen: "127.0.0.1:0", PreferIPv4: true, MDNS: node.MDNSAdvertiser{Advertiser: mdns.NewNoop()}},
		Commissioning:      node.Commissioning{Passcode: 20202021, Discriminator: 3840, PBKDFIterations: 1000, Salt: []byte("SPAKE2P Key Salt")},
		ProductDescription: node.ProductDescription{VendorID: 0xFFF1, ProductID: 0x8001},
		BasicInformation: node.BasicInformation{
			VendorName: "go-fabric test", ProductName: "dcl test", NodeLabel: "dcl", SerialNumber: "DCL-1",
			HardwareVersion: 1, HardwareVersionString: "1", SoftwareVersion: 1, SoftwareVersionString: "1",
		},
		Attestation: node.AttestationMaterial{Chain: chain},
		Store:       node.StoreDB{DB: db},
		Logger:      slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	addr, err := net.ResolveUDPAddr("udp", n.Bridge().LocalAddr())
	if err != nil {
		t.Fatal(err)
	}
	return addr
}
