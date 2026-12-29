// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// labelWatch is a subscription of the controller to the device's NodeLabel
// and ShutDown event, and what arrived on it.
type labelWatch struct {
	sub      *interaction.Subscription
	label    atomic.Pointer[string]
	shutDown atomic.Bool
}

func watchLabel(t *testing.T, p *fabrictest.Pair) *labelWatch {
	t.Helper()
	w := &labelWatch{}
	take := func(r *interaction.Report) {
		if v, ok := r.Value(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel); ok {
			label := v.El.String
			w.label.Store(&label)
		}
		for i := range r.Events {
			if e := &r.Events[i]; e.Path.Cluster == basicinfo.ClusterID && e.Path.Event == basicinfo.EventShutDown {
				w.shutDown.Store(true)
			}
		}
	}
	sub, err := fabrictest.Subscribe(parityCtx(t), p, interaction.SubscribeRequest{
		Attributes:         []im.ConcreteAttributePath{{Cluster: basicinfo.ClusterID, Attribute: basicinfo.AttrNodeLabel, HasEndpoint: true, HasCluster: true, HasAttribute: true}},
		Events:             []im.ConcreteEventPath{{Cluster: basicinfo.ClusterID, Event: basicinfo.EventShutDown, HasEndpoint: true, HasCluster: true, HasEvent: true}},
		MinIntervalFloor:   interaction.Interval(0),
		MaxIntervalCeiling: interaction.Interval(time.Minute),
		Updated:            func(_ context.Context, r *interaction.Report) error { take(r); return nil },
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	w.sub = sub
	return w
}

// rename changes the device's NodeLabel and waits for the report of it.
func (w *labelWatch) rename(t *testing.T, site *fabrictest.Site, p *fabrictest.Pair, label string) {
	t.Helper()
	ctx := parityCtx(t)
	if err := p.Device.Act(func(n *node.Node) error { return n.SetNodeLabel(ctx, label) }); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the report of "+label, func() bool {
		got := w.label.Load()
		return got != nil && *got == label
	}); err != nil {
		t.Fatal(err)
	}
}

// deviceSubscription is the one subscription the device holds.
func deviceSubscription(t *testing.T, d *fabrictest.Device) subscription.Info {
	t.Helper()
	subs := d.Node().Subscriptions().Snapshot()
	if len(subs) != 1 {
		t.Fatalf("the device holds %d subscriptions, want one", len(subs))
	}
	return subs[0]
}

// onClientStack reports whether id is a session the device opened.
func onClientStack(d *fabrictest.Device, addr exchange.PeerAddress, id datatype.SessionID) bool {
	for _, s := range d.Node().Peers().Get(addr).Sessions() {
		if s.ID() == id {
			return true
		}
	}
	return false
}

// TestSubscribeOnAClientSession: the controller's subscription on the
// session the device opened reports there; the ShutDown event of a stopping
// device still reaches it (matter.js
// packages/protocol/src/session/SessionManager.ts:1197-1213 at 2fc8945be
// flushes the subscriptions of every session, whoever opened it).
func TestSubscribeOnAClientSession(t *testing.T) {
	site, p, ctlAddr := controllerOnClientSession(t)
	w := watchLabel(t, p)
	if s := deviceSubscription(t, p.Device); !onClientStack(p.Device, ctlAddr, s.SessionID) || s.FabricIndex != ctlAddr.FabricIndex || s.PeerNodeID != ctlAddr.NodeID {
		t.Fatalf("subscription %+v, want it on the device's own session with %+v", s, ctlAddr)
	}
	if occ := p.Device.Node().Sessions().Occupancy(); occ.Held != 1 || occ.Live != 0 {
		t.Fatalf("Occupancy %+v, want the client session's id held", occ)
	}
	w.rename(t, site, p, "on the device's session")
	ctx := parityCtx(t)
	if err := site.Run(ctx, p.Device.Stop); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the ShutDown event", w.shutDown.Load); err != nil {
		t.Fatal(err)
	}
}

// TestSubscriptionFollowsAcrossStacks: a subscription moves to the newer
// session of its subscriber in either direction — from the session the
// controller opened to one the device opens, and back to one the controller
// opens after — keeps its id and reports on, and the end of the session it
// left does not reach it (matter.js
// packages/protocol/src/session/SessionManager.ts:758-777, :1241-1258 and
// packages/node/src/node/server/ServerSubscription.ts:819-834 at 2fc8945be).
func TestSubscriptionFollowsAcrossStacks(t *testing.T) {
	ctx := parityCtx(t)
	site := tcpSite(t)
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("l:1"), Name: "l"})
	if err != nil {
		t.Fatal(err)
	}
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{light}, Configure: func(cfg *node.Config) {
		cfg.Client = &node.ClientConfig{}
	}}})
	ctlAddr := exchange.PeerAddress{FabricIndex: oneFabric(t, p.Device).FabricIndex, NodeID: p.Controller.Fabric().RootNodeID}
	w := watchLabel(t, p)
	first := deviceSubscription(t, p.Device)
	if live := p.Device.Node().Sessions().Sessions(); len(live) != 1 || live[0].SessionID != first.SessionID {
		t.Fatalf("sessions %+v, subscription %+v; want it on the controller's session", live, first)
	}

	deviceConnects(t, site, p, ctlAddr)
	moved := deviceSubscription(t, p.Device)
	if moved.ID != first.ID || !onClientStack(p.Device, ctlAddr, moved.SessionID) {
		t.Fatalf("subscription %+v after the device's own session, want %d there", moved, first.ID)
	}
	if err := site.Run(ctx, func(context.Context) error {
		p.Device.Node().Sessions().CloseAllGraceful(time.Now().Add(time.Second))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w.rename(t, site, p, "on the device's session")

	// The controller gives its sessions up without a word to the device and
	// connects again.
	pr := fabrictestseam.PairOf(p).Peer()
	if err := site.Run(ctx, func(ctx context.Context) error {
		pr.Exchanges().HandlePeerLossBefore(pr.Address(), errors.New("test: the controller lost the device"), nil)
		_, err := fabrictestseam.PairOf(p).Connect(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the subscription back on the controller's session", func() bool {
		s := deviceSubscription(t, p.Device)
		live := p.Device.Node().Sessions().Sessions()
		return s.ID == first.ID && len(live) == 1 && live[0].SessionID == s.SessionID
	}); err != nil {
		t.Fatal(err)
	}
	if clientSessionsWith(p.Device, ctlAddr) != 1 {
		t.Fatal("the session the subscription left did not stay open")
	}
	w.rename(t, site, p, "on the controller's new session")
}
