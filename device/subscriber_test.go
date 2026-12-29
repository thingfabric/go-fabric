// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device_test

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// reportSpy records the paths each report carries.
type reportSpy struct {
	mu    sync.Mutex
	calls [][]im.ConcreteAttributePath
}

func (s *reportSpy) send(_ context.Context, _ *subscription.Subscription, r subscription.Report) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, r.Paths)
}

func (s *reportSpy) reported() []im.ConcreteAttributePath {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []im.ConcreteAttributePath
	for _, c := range s.calls {
		out = append(out, c...)
	}
	return out
}

// dial is a host server that reads its level through a port and notifies
// when the port moves — a contract.ChangeNotifier the host never relays
// with WithChangeNotifier.
type dial struct {
	mu    sync.Mutex
	value uint8
	cbs   []func()
}

func (d *dial) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.value, attrID == 0
}

func (*dial) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}
func (*dial) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) { return nil, nil }

// MatterDescribe implements [contract.ClusterServer].
func (d *dial) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         0xFFF1_FC04,
		Reportable: []datatype.AttributeID{0},
	}
}

func (d *dial) OnMatterValueChanged(fn func(context.Context)) func() {
	cb := func() { fn(context.Background()) }
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cbs = append(d.cbs, cb)
	return func() {}
}

func (d *dial) turn(v uint8) {
	d.mu.Lock()
	d.value = v
	cbs := slices.Clone(d.cbs)
	d.mu.Unlock()
	for _, cb := range cbs {
		cb()
	}
}

var _ contract.ChangeNotifier = (*dial)(nil)

// TestServerChangesReachASubscriberWithoutWithChangeNotifier: a default
// onoff.Server changed by Set, and a host server that notifies its own
// change, reach a subscriber of a device on a node although the device was
// built without WithChangeNotifier — the bridge hears every mounted
// server's notifier (bridge/subscribe.go), as matter.js reports each
// behavior's change through its own Datasource (#noteIfChanged,
// Datasource.ts:1692-1711).
func TestServerChangesReachASubscriberWithoutWithChangeNotifier(t *testing.T) {
	t.Parallel()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	n, err := node.New(context.Background(), node.Config{
		Surface:       surface.Policies{Version: surface.Matter16},
		Network:       node.Network{Listen: "127.0.0.1:0", PreferIPv4: true, MDNS: node.MDNSOff{}},
		Commissioning: node.Commissioning{Passcode: 20202021, Discriminator: 3840, PBKDFIterations: 1000, Salt: []byte("SPAKE2P Key Salt")},
		ProductDescription: node.ProductDescription{
			VendorID: 0xFFF1, ProductID: 0x8001,
		},
		BasicInformation: node.BasicInformation{
			VendorName: "go-fabric test", ProductName: "device test", NodeLabel: "device test", SerialNumber: "DEVICE-TEST-1",
			HardwareVersion: 1, HardwareVersionString: "1", SoftwareVersion: 1, SoftwareVersionString: "1",
		},
		Store:  node.StoreDB{DB: db},
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })

	knob := &dial{}
	lamp, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("lamp"), Name: "Lamp"}, device.HostServer(knob))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := n.Aggregator().Add(ctx, lamp); err != nil {
		t.Fatal(err)
	}
	// The test's subscription manager is attached before Start: from
	// Start on the bridge's required ports are fixed
	// (bridge.ErrRequiredPortFixed).
	mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
	if err := n.Bridge().AttachSubscriptionManager(mgr); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var ep datatype.EndpointNumber
	for _, e := range n.Bridge().Topology().Bridged() {
		if e.SourceKey != nil && e.SourceKey.String() == "lamp" {
			ep = e.ID
		}
	}
	if ep == 0 {
		t.Fatal("lamp not assembled")
	}

	onOffPath := im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: ep, Cluster: onoffdef.ClusterID, Attribute: onoffdef.AttrOnOff}
	knobPath := im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: ep, Cluster: knob.MatterDescribe().ID, Attribute: 0}
	for name, c := range map[string]struct {
		path   im.ConcreteAttributePath
		change func()
	}{
		"onoff.Server Set": {onOffPath, func() { _ = lamp.OnOff().Set(context.Background(), onoffdef.Patch{OnOff: new(true)}) }},
		"host server":      {knobPath, func() { knob.turn(5) }},
	} {
		spy := &reportSpy{}
		mgr.SetReportSender(spy.send) // in place of the bridge's sender
		const sessionID = 1
		if _, err := mgr.Subscribe(subscription.SubscribeArgs{
			PeerNodeID: 1, SessionID: sessionID, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{c.path},
		}); err != nil {
			t.Fatal(err)
		}
		c.change()
		subscriptionseam.Of(mgr).Tick(ctx, time.Now().Add(2*time.Second))
		if got := spy.reported(); !slices.Contains(got, c.path) {
			t.Errorf("%s: reported %v, want %v", name, got, c.path)
		}
		mgr.CloseSession(sessionID)
	}
}
