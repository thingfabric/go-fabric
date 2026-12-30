// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"net/http"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
)

// testDeps is a test's [deps]: each set function replaces one operation,
// every other one is the manager's live dependency. node stands in for the
// registry's view of a peer, as OtaTest's peers are the controller's
// ClientNodes (SoftwareUpdateManager.ts:599-612, :1574-1588 at 2fc8945be):
// false is no node with the address. presenceOf, when set, answers
// presence ahead of node. bdxSession and disableTransfer
// stand in for the BDX responder, as OtaTest replaces
// BdxProtocol.sessionFor and disablePeerForScope (OtaTest.ts:5716-5726 at
// 2fc8945be); announce for the AnnounceOTAProvider invoke, as its
// interceptAnnouncements replaces announceOtaProvider (OtaTest.ts:3711-3730
// at 2fc8945be).
type testDeps struct {
	live deps

	// nodes, when set, are the nodes that take an update now.
	nodes           []prepared
	presenceOf      func() func(exchange.PeerAddress) bool
	node            func(p exchange.PeerAddress) (nodeView, bool)
	announce        func(ctx context.Context, p exchange.PeerAddress, endpoint datatype.EndpointNumber) error
	bdxSession      func(p exchange.PeerAddress) bdxTransfer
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

func (d *testDeps) updatable(only *client.Node) []prepared {
	if d.nodes != nil {
		return d.nodes
	}
	return d.live.updatable(only)
}

func (d *testDeps) products() []product {
	if d.nodes == nil {
		return d.live.products()
	}
	out := make([]product, 0, len(d.nodes))
	for _, n := range d.nodes {
		out = append(out, product{datatype.VendorID(n.vendorID), n.productID})
	}
	return out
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

func (d *testDeps) disablePeer(p exchange.PeerAddress) error {
	if d.disableTransfer != nil {
		return d.disableTransfer(p)
	}
	return d.live.disablePeer(p)
}

// ledgerTransport is the HTTP side of a test's ledger.
type ledgerTransport func(*http.Request) (*http.Response, error)

func (f ledgerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// imagesOf is an image store whose production ledger answers with f.
func imagesOf(f ledgerTransport) *softwareupdate.Images {
	return softwareupdate.NewImages(softwareupdate.ImagesConfig{
		Logger: quietLog(),
		Ledger: &dcl.OTAVersions{Client: &dcl.Client{BaseURL: "https://ledger.invalid", HTTPClient: &http.Client{Transport: f}}},
	})
}

// productNode is a node of the product at version 1 that takes an update.
func productNode(p exchange.PeerAddress, pid uint16) prepared {
	return prepared{peer: p, vendorID: 0xFFF1, productID: pid, softwareVersion: 1}
}

// nodeView is what a test's registry says of a peer's node: its cached
// Basic Information (nil without) and the endpoint of its OTA requestor
// while the node is applicable for updates (nil while it is not).
type nodeView struct {
	basic    *basicinfo.State
	endpoint *datatype.EndpointNumber
}

// tapped are a manager's events with a look at each as it is emitted, on the emitting
// goroutine and before the observers have it. For an UpdateTransferProgress m.mu
// is held, so the look must not call into the manager.
type tapped struct {
	events
	look func(softwareupdate.UpdateEvent)
}

func (e tapped) emit(ev softwareupdate.UpdateEvent) {
	e.look(ev)
	e.events.emit(ev)
}

// tap sets the look at m's events, in place of an earlier one, before m runs.
func (m *Manager) tap(look func(softwareupdate.UpdateEvent)) {
	below := m.obs
	if e, ok := below.(tapped); ok {
		below = e.events
	}
	m.obs = tapped{below, look}
}

// untapped is m's own delivery.
func (m *Manager) untapped() *observers {
	if e, ok := m.obs.(tapped); ok {
		return e.events.(*observers) //nolint:forcetypeassert // New's
	}
	return m.obs.(*observers) //nolint:forcetypeassert // New's
}
