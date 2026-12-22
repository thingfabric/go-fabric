// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"context"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// testDeps is a test's [deps]: each set function replaces one operation,
// every other one is the manager's live dependency. node stands in for the
// registry's view of a peer, as OtaTest's peers are the controller's
// ClientNodes (SoftwareUpdateManager.ts:599-612, :1574-1588 at effbe2151):
// false is no node with the address. presenceOf, when set, answers
// presence ahead of node. bdxSession, admitTransfer and disableTransfer
// stand in for the BDX responder, as OtaTest replaces
// BdxProtocol.sessionFor and disablePeerForScope (OtaTest.ts:5716-5726 at
// effbe2151); announce for the AnnounceOTAProvider invoke, as its
// interceptAnnouncements replaces announceOtaProvider (OtaTest.ts:3711-3728
// at effbe2151).
type testDeps struct {
	live deps

	check           func(ctx context.Context) error
	query           func(ctx context.Context, only *client.Node, includeStored bool) ([]softwareupdate.PeerUpdate, bool, error)
	emitted         func(softwareupdate.UpdateEvent)
	presenceOf      func() func(exchange.PeerAddress) bool
	node            func(p exchange.PeerAddress) (nodeView, bool)
	announce        func(ctx context.Context, p exchange.PeerAddress, endpoint datatype.EndpointNumber) error
	bdxSession      func(p exchange.PeerAddress) bdxTransfer
	admitTransfer   func(p exchange.PeerAddress) mattercore.OTATransfer
	disableTransfer func(p exchange.PeerAddress) error
}

var _ deps = (*testDeps)(nil)

// seams installs a testDeps over m's dependencies, once, and returns it;
// set its functions before the manager runs.
func (m *Manager) seams() *testDeps {
	if d, ok := m.deps.(*testDeps); ok {
		return d
	}
	d := &testDeps{live: m.deps}
	m.deps = d
	return d
}

func (d *testDeps) checkUpdates(ctx context.Context) error {
	if d.check != nil {
		return d.check(ctx)
	}
	return d.live.checkUpdates(ctx)
}

func (d *testDeps) queryProducts(ctx context.Context, only *client.Node, includeStored bool) ([]softwareupdate.PeerUpdate, bool, error) {
	if d.query != nil {
		return d.query(ctx, only, includeStored)
	}
	return d.live.queryProducts(ctx, only, includeStored)
}

func (d *testDeps) observeEvent(ev softwareupdate.UpdateEvent) {
	if d.emitted != nil {
		d.emitted(ev)
	}
}

func (d *testDeps) nodesPresent() func(exchange.PeerAddress) bool {
	switch {
	case d.presenceOf != nil:
		return d.presenceOf()
	case d.node != nil:
		return func(p exchange.PeerAddress) bool { _, ok := d.node(p); return ok }
	}
	return d.live.nodesPresent()
}

func (d *testDeps) nodePresent(p exchange.PeerAddress) bool {
	if d.node != nil {
		_, ok := d.node(p)
		return ok
	}
	return d.live.nodePresent(p)
}

func (d *testDeps) nodeBasicInformation(p exchange.PeerAddress) (basicinfo.State, bool) {
	if d.node != nil {
		v, ok := d.node(p)
		if !ok || v.basic == nil {
			return basicinfo.State{}, false
		}
		return *v.basic, true
	}
	return d.live.nodeBasicInformation(p)
}

func (d *testDeps) nodeOTARequestor(p exchange.PeerAddress) (endpoint datatype.EndpointNumber, vid datatype.VendorID, pid uint16, found, applicable bool) {
	if d.node != nil {
		v, ok := d.node(p)
		if !ok {
			return 0, 0, 0, false, false
		}
		if v.endpoint == nil || v.basic == nil {
			return 0, 0, 0, true, false
		}
		return *v.endpoint, v.basic.VendorId, v.basic.ProductId, true, true
	}
	return d.live.nodeOTARequestor(p)
}

func (d *testDeps) announceProvider(ctx context.Context, a *announcements, p exchange.PeerAddress, endpoint datatype.EndpointNumber) error {
	if d.announce != nil {
		return d.announce(ctx, p, endpoint)
	}
	return d.live.announceProvider(ctx, a, p, endpoint)
}

func (d *testDeps) transferOf(p exchange.PeerAddress, r *bdx.Responder) bdxTransfer {
	if d.bdxSession != nil {
		return d.bdxSession(p)
	}
	return d.live.transferOf(p, r)
}

func (d *testDeps) admissionOf(p exchange.PeerAddress, r *bdx.Responder) mattercore.OTATransfer {
	if d.admitTransfer != nil {
		return d.admitTransfer(p)
	}
	return d.live.admissionOf(p, r)
}

func (d *testDeps) disablePeer(p exchange.PeerAddress) error {
	if d.disableTransfer != nil {
		return d.disableTransfer(p)
	}
	return d.live.disablePeer(p)
}
