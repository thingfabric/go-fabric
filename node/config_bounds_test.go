// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/tls"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestValidateBoundsTheUncheckedFields: Config.Validate refuses, with
// ErrInvalidConfig, the values no other check bounded — and still takes
// the defaults and the documented sentinels beside them.
func TestValidateBoundsTheUncheckedFields(t *testing.T) {
	t.Parallel()
	neg := -time.Second
	zero := time.Duration(0)
	for _, tc := range []struct {
		name    string
		edit    func(*node.Config)
		refused bool
	}{
		{"Health.Interval 1ns", func(c *node.Config) { c.Health = &node.Health{Interval: time.Nanosecond} }, true},
		{"Health.Interval 1s", func(c *node.Config) { c.Health = &node.Health{Interval: time.Second} }, false},
		{"Health.Interval 0", func(c *node.Config) { c.Health = &node.Health{} }, false},
		{"Network.InterfaceCheck 1ms", func(c *node.Config) { c.Network.InterfaceCheck = time.Millisecond }, true},
		{"Network.InterfaceCheck off", func(c *node.Config) { c.Network.InterfaceCheck = -1 }, false},
		{"OTA.MaxDownloadSize negative", func(c *node.Config) {
			c.OTA = &node.OTAConfig{Dir: "x", Applier: newInPlaceOTAApplier(), MaxDownloadSize: -1}
		}, true},
		{"OTA.HTTPSIdleTimeout negative", func(c *node.Config) {
			c.OTA = &node.OTAConfig{Dir: "x", Applier: newInPlaceOTAApplier(), HTTPSIdleTimeout: -1}
		}, true},
		{"OTA.AnnouncedUpdateQueryDelay negative", func(c *node.Config) {
			c.OTA = &node.OTAConfig{Dir: "x", Applier: newInPlaceOTAApplier(), AnnouncedUpdateQueryDelay: neg}
		}, true},
		{"OTA.AnnouncedUpdateQueryDelay 0", func(c *node.Config) {
			c.OTA = &node.OTAConfig{Dir: "x", Applier: newInPlaceOTAApplier(), AnnouncedUpdateQueryDelay: zero}
		}, false},
		{"ProductDescription.DeviceType unknown", func(c *node.Config) { c.ProductDescription.DeviceType = 0xFFFE }, true},
		{"ProductDescription.DeviceType OnOffLight", func(c *node.Config) { c.ProductDescription.DeviceType = 0x0100 }, false},
		{"MDNSResponder.HostName with .local", func(c *node.Config) { c.Network.MDNS = node.MDNSResponder{HostName: "bridge.local"} }, true},
		{"MDNSResponder.HostName 41 bytes", func(c *node.Config) { c.Network.MDNS = node.MDNSResponder{HostName: strings.Repeat("h", 41)} }, true},
		{"MDNSResponder.HostName 40 bytes", func(c *node.Config) { c.Network.MDNS = node.MDNSResponder{HostName: strings.Repeat("h", 40)} }, false},
		{"MDNSResponder.HostName label", func(c *node.Config) { c.Network.MDNS = node.MDNSResponder{HostName: "bridge-1"} }, false},
		{"TLS.MaxRootCertificates 4", func(c *node.Config) { c.TLS = &node.TLSConfig{CertificatePort: tlsKeys{}, MaxRootCertificates: 4} }, true},
		{"TLS.MaxClientCertificates 4", func(c *node.Config) { c.TLS = &node.TLSConfig{CertificatePort: tlsKeys{}, MaxClientCertificates: 4} }, true},
		{"TLS.MaxProvisioned 255", func(c *node.Config) { c.TLS = &node.TLSConfig{CertificatePort: tlsKeys{}, MaxProvisioned: 255} }, true},
		{"TLS.MaxProvisioned 4", func(c *node.Config) { c.TLS = &node.TLSConfig{CertificatePort: tlsKeys{}, MaxProvisioned: 4} }, true},
		{"TLS defaults", func(c *node.Config) { c.TLS = &node.TLSConfig{CertificatePort: tlsKeys{}} }, false},
		{"TLS bounds", func(c *node.Config) {
			c.TLS = &node.TLSConfig{CertificatePort: tlsKeys{}, MaxRootCertificates: 5, MaxClientCertificates: 5, MaxProvisioned: 254}
		}, false},
	} {
		cfg := minimalConfig(nil)
		cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
		tc.edit(&cfg)
		err := cfg.Validate()
		if refused := err != nil; refused != tc.refused || refused && !errors.Is(err, node.ErrInvalidConfig) {
			t.Errorf("%s: Validate() = %v, want refused %v (ErrInvalidConfig)", tc.name, err, tc.refused)
		}
	}
}

// TestTLSConfigBoundsAgreeWithTheCluster: the capacities Validate takes
// are the ones the cluster/tls constructors take, at each edge, so
// Validate and New never disagree.
func TestTLSConfigBoundsAgreeWithTheCluster(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, v := range []uint8{1, 4, 5, 6, 253, 254, 255} {
		cfg := minimalConfig(nil)
		cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
		cfg.TLS = &node.TLSConfig{CertificatePort: tlsKeys{}, MaxRootCertificates: v, MaxClientCertificates: v}
		_, certErr := tls.NewCertificateManagement(ctx, tls.CertificateManagementConfig{Version: versiontest.Profile(), Port: tlsKeys{}, MaxRootCertificates: v, MaxClientCertificates: v})
		if (cfg.Validate() == nil) != (certErr == nil) {
			t.Errorf("certificate capacity %d: Validate %v, the cluster %v", v, cfg.Validate(), certErr)
		}
		cfg.TLS = &node.TLSConfig{CertificatePort: tlsKeys{}, MaxProvisioned: v}
		_, clientErr := tls.NewClientManagement(ctx, tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: v})
		if (cfg.Validate() == nil) != (clientErr == nil) {
			t.Errorf("MaxProvisioned %d: Validate %v, the cluster %v", v, cfg.Validate(), clientErr)
		}
	}
}
