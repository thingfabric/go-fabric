// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
)

// TestConfigRefusesPairsOneOfWhichWouldBeDropped: Validate refuses a host
// Advertiser beside a Network.MDNS that only the node's own advertiser reads,
// a deprecated Config limit that differs from its Limits field, and an
// advertised device name over 32 bytes.
func TestConfigRefusesPairsOneOfWhichWouldBeDropped(t *testing.T) {
	t.Parallel()
	base := func() node.Config {
		cfg := minimalConfig(nil)
		cfg.Store = node.StorePath{Path: "unused.db"}
		return cfg
	}
	for _, tc := range []struct {
		name   string
		edit   func(*node.Config)
		refuse bool
	}{
		{"MDNSAdvertiser without its advertiser", func(c *node.Config) { c.Network.MDNS = node.MDNSAdvertiser{} }, true},
		{"a pointer to an MDNS variant", func(c *node.Config) { c.Network.MDNS = &node.MDNSOff{} }, true},
		{"MDNSOff", func(c *node.Config) { c.Network.MDNS = node.MDNSOff{} }, false},
		{"the node's own advertiser with MDNS", func(c *node.Config) { c.Network.MDNS = node.MDNSResponder{HostName: "host"} }, false},
		{"Limits.SupportedFabrics below the bound", func(c *node.Config) { c.Limits.SupportedFabrics = 4 }, true},
		{"Limits.SupportedFabrics at the lower bound", func(c *node.Config) { c.Limits.SupportedFabrics = 5 }, false},
		{"Limits.SupportedFabrics above the bound", func(c *node.Config) { c.Limits.SupportedFabrics = 255 }, true},
		{"Limits.MaxPathsPerInvoke alone", func(c *node.Config) { c.Limits.MaxPathsPerInvoke = 3 }, false},
		{"ProductDescription.Name of 32 bytes", func(c *node.Config) { c.ProductDescription.Name = strings.Repeat("n", 32) }, false},
		{"ProductDescription.Name of 33 bytes", func(c *node.Config) { c.ProductDescription.Name = strings.Repeat("n", 33) }, true},
		{"NodeLabel standing in, 33 bytes", func(c *node.Config) { c.BasicInformation.NodeLabel = strings.Repeat("l", 33) }, true},
		// The NodeLabel's own constraint refuses it behind a Name too.
		{"a long NodeLabel behind a Name", func(c *node.Config) {
			c.ProductDescription.Name = "short"
			c.BasicInformation.NodeLabel = strings.Repeat("l", 33)
		}, true},
	} {
		cfg := base()
		tc.edit(&cfg)
		err := cfg.Validate()
		if refused := errors.Is(err, node.ErrInvalidConfig); refused != tc.refuse {
			t.Errorf("%s: Validate() = %v, want refused %v", tc.name, err, tc.refuse)
		}
	}
}

// TestLimitsFieldsReachTheNode: a limit set on Limits is the one the node
// serves.
func TestLimitsFieldsReachTheNode(t *testing.T) {
	t.Parallel()
	cfg := minimalConfig(openDB(t, t.TempDir()+"/node.db"))
	cfg.Limits.SupportedFabrics = 7
	cfg.Limits.MaxPathsPerInvoke = 1
	cfg.Network.MDNS = node.MDNSAdvertiser{Advertiser: mdns.NewNoop()}
	n := newNode(t, cfg)
	if v, ok := n.Root().OperationalCredentials.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002); !ok || v != uint8(7) {
		t.Errorf("SupportedFabrics = %v (%v), want 7", v, ok)
	}
	if v, ok := n.Root().BasicInformation.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0016); !ok || v != uint16(1) {
		t.Errorf("MaxPathsPerInvoke = %v (%v), want 1", v, ok)
	}
}
