// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package topology_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	wifidiagdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkdiagnostics"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/topology"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
)

var siteBSSID = []byte{0x02, 0x00, 0x5E, 0x10, 0x00, 0x01}

// link is a node.WiFiReporter of one association at -72 dBm.
type link struct{}

func (link) BSSID(context.Context) ([]byte, error) { return bytes.Clone(siteBSSID), nil }
func (link) SecurityType(context.Context) (wifidiagdef.SecurityTypeEnum, error) {
	return wifidiagdef.SecurityTypeWpa2, nil
}

func (link) WiFiVersion(context.Context) (wifidiagdef.WiFiVersionEnum, error) {
	return wifidiagdef.WiFiVersionAx, nil
}
func (link) ChannelNumber(context.Context) (uint16, error)          { return 6, nil }
func (link) RSSI(context.Context) (int8, error)                     { return -72, nil }
func (link) BeaconLostCount(context.Context) (uint32, error)        { return 0, nil }
func (link) BeaconRxCount(context.Context) (uint32, error)          { return 0, nil }
func (link) PacketMulticastRxCount(context.Context) (uint32, error) { return 0, nil }
func (link) PacketMulticastTxCount(context.Context) (uint32, error) { return 0, nil }
func (link) PacketUnicastRxCount(context.Context) (uint32, error)   { return 0, nil }
func (link) PacketUnicastTxCount(context.Context) (uint32, error)   { return 0, nil }
func (link) CurrentMaxRate(context.Context) (uint64, error)         { return 0, errors.ErrUnsupported }
func (link) OverrunCount(context.Context) (uint64, error)           { return 0, nil }
func (link) ResetCounts(context.Context)                            {}

// joinAll is a Wi-Fi driver that joins every network.
type joinAll struct{}

func (joinAll) ScanNetworks(context.Context, []byte) (status uint8, debugText string, results []contract.WiFiScanResult) {
	return 0, "", nil
}

func (joinAll) ConnectNetwork(context.Context, []byte, []byte) (status uint8, debugText string, errorValue int32) {
	return 0, "", 0
}

// TestServiceOnASite: a controller built with controller.New on a
// fabrictest site pairs a Wi-Fi device (WiFiNetworkDiagnostics and a Wi-Fi
// NetworkCommissioning on its root) and an Ethernet one; a Refresh reads
// the Wi-Fi station's diagnostics and the graph holds the station, its
// access point and the link at the reported RSSI, and the Ethernet node
// without one. The observer hears of it; the Ethernet node's decommission
// reaches the service through its observers of the registry. A Thread node
// cannot stand on a site — the module's nodes have no Thread radio — so
// the Thread rules are held by the pure Build tests.
func TestServiceOnASite(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	wifiDev := site.AddDevice(fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.Network.WiFi = &node.WiFi{Reporter: link{}, Driver: joinAll{}}
	}})
	ethDev := site.AddDevice(fabrictest.Topology{})

	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var c *controller.Controller
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		c, err = controller.New(ctx, cfg)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Run(context.Background(), c.Close) })
	pair := func(dev *fabrictest.Device) *client.Node {
		t.Helper()
		code, err := setup.ManualCode(dev.Discriminator(), dev.Passcode())
		if err != nil {
			t.Fatal(err)
		}
		var n *client.Node
		if err := site.Run(ctx, func(ctx context.Context) (err error) {
			n, err = c.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
			return err
		}); err != nil {
			t.Fatalf("Pair: %v", err)
		}
		return n
	}
	// The site's devices share a pairing code, so which Pair commissions
	// which device is discovery's choice: tell them apart by their root.
	wifiNode, ethNode := pair(wifiDev), pair(ethDev)
	if img, _ := topology.ImageOf(wifiNode); img.NetworkFeatures&netcommdef.FeatureWiFiNetworkInterface == 0 {
		wifiNode, ethNode = ethNode, wifiNode
	}
	if err := site.Eventually(ctx, "both nodes connected", func() bool {
		return wifiNode.ConnectionState() == client.Connected && ethNode.ConnectionState() == client.Connected
	}); err != nil {
		t.Fatal(err)
	}

	// The controller keeps a border-router registry by default, which
	// the service builds with: none is on the site's LAN.
	if c.BorderRouters() == nil || len(c.BorderRouters().List()) != 0 {
		t.Fatalf("the controller's border-router registry: %v", c.BorderRouters())
	}
	svc := topology.New(c, topology.Config{Clock: cfg.Clock})
	t.Cleanup(svc.Close)
	var mu sync.Mutex
	var seen []topology.Topology
	svc.OnChanged(func(_ context.Context, t topology.Topology) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, t)
	})

	var topo topology.Topology
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		topo, err = svc.Refresh(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wifiImg, ok := topology.ImageOf(wifiNode)
	if !ok {
		t.Fatal("ImageOf: the paired node is not commissioned")
	}
	ethImg, _ := topology.ImageOf(ethNode)
	wifiID, ethID := id(uint64(wifiImg.NodeID)), id(uint64(ethImg.NodeID))
	nodes := map[string]topology.Node{}
	for _, n := range topo.Nodes {
		nodes[n.ID] = n
	}
	station := nodes[wifiID]
	if station.Kind != topology.KindMatter || station.NetworkType != topology.NetworkWiFi || station.Role != topology.RoleStation ||
		station.BSSID != "02:00:5E:10:00:01" || !station.Available || len(station.Addresses) == 0 {
		t.Errorf("station = %+v", station)
	}
	if ap := nodes["ap_02005E100001"]; ap.Kind != topology.KindWiFiAP || ap.BSSID != station.BSSID || ap.SSID != station.SSID {
		t.Errorf("access point = %+v", ap)
	}
	if eth := nodes[ethID]; eth.NetworkType != topology.NetworkEthernet || eth.Role != "" {
		t.Errorf("ethernet node = %+v", eth)
	}
	if len(topo.Connections) != 1 {
		t.Fatalf("connections = %+v", topo.Connections)
	}
	if l := topo.Connections[0]; l.Source != wifiID || l.Target != "ap_02005E100001" || l.Strength != topology.StrengthMedium ||
		l.SourceToTarget == nil || l.SourceToTarget.RSSI == nil || *l.SourceToTarget.RSSI != -72 {
		t.Errorf("link = %+v", l)
	}
	mu.Lock()
	n := len(seen)
	mu.Unlock()
	if n != 1 {
		t.Fatalf("observer told %d times, want 1", n)
	}

	// The ethernet node goes away: its decommission reaches the service
	// through its registry observers and, after the debounce, the observer.
	if err := site.Run(ctx, func(ctx context.Context) error { return c.Registry().Decommission(ctx, ethNode) }); err != nil {
		t.Fatalf("Decommission: %v", err)
	}
	site.Fake().Advance(topology.DefaultDebounce)
	if err := site.Eventually(ctx, "the decommission rebuilt", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seen) == 2 && len(seen[1].Nodes) == 2
	}); err != nil {
		t.Fatalf("after the decommission: %v", err)
	}
}

func id(n uint64) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{digits[n%10]}, b...)
	}
	return string(b)
}

// TestServiceWithTheRegistryDisabled: a controller built with its
// border-router registry disabled hands out a nil *brdiscovery.Registry;
// wired into topology.New through Config.BorderRouters — where the nil
// pointer is a non-nil interface — the service builds a topology without
// border routers and closes without a panic.
func TestServiceWithTheRegistryDisabled(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	cfg.BorderRouters.Disabled = true
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var c *controller.Controller
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		c, err = controller.New(ctx, cfg)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Run(context.Background(), c.Close) })
	if c.BorderRouters() != nil {
		t.Fatalf("the disabled registry: %v, want nil", c.BorderRouters())
	}
	if got := c.BorderRouters().List(); len(got) != 0 {
		t.Fatalf("the disabled registry lists %v", got)
	}
	svc := topology.New(c, topology.Config{BorderRouters: c.BorderRouters(), Clock: cfg.Clock})
	for _, n := range svc.Topology().Nodes {
		if n.Kind == topology.KindBorderRouter {
			t.Fatalf("a border router without a registry: %+v", n)
		}
	}
	svc.Close()
}
