// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// deps is what the manager reaches outside its own state: the registry's
// nodes, the AnnounceOTAProvider invoke and the BDX responder's "ota"
// transfers. The manager runs on [liveDeps]; a test replaces single operations
// before the manager runs, as matter.js's OtaTest replaces
// BdxProtocol.sessionFor, disablePeerForScope and announceOtaProvider.
type deps interface {
	// updatable are the nodes that take an update now, in the registry's
	// order; only narrows them to one node, nil is every node.
	updatable(only *client.Node) []prepared
	// products are the products the registry's nodes report, whether they take
	// an update now or not.
	products() []product
	// nodesPresent answers, from one read of the registry, whether a node has
	// a peer's address.
	nodesPresent() func(exchange.PeerAddress) bool
	// nodePresent answers it for one peer by one lookup.
	nodePresent(p exchange.PeerAddress) bool
	// nodeBasicInformation is the node's cached Basic Information.
	nodeBasicInformation(p exchange.PeerAddress) (basicinfo.State, bool)
	// nodeOTARequestor is the node's OTA requestor endpoint, vendor and
	// product: found false without a node, applicable false for a node that
	// takes no updates now.
	nodeOTARequestor(p exchange.PeerAddress) (endpoint datatype.EndpointNumber, vid datatype.VendorID, pid uint16, found, applicable bool)
	// announceProvider sends AnnounceOTAProvider (UpdateAvailable) to the node's
	// requestor endpoint under ctx, the announcement's abort.
	announceProvider(ctx context.Context, a *announcements, p exchange.PeerAddress, endpoint datatype.EndpointNumber) error
	// transferOf is the node's running "ota" transfer on r, nil without. It
	// may run with m.mu held.
	transferOf(p exchange.PeerAddress, r *bdx.Responder) bdxTransfer
	// disablePeer disables the node for the "ota" scope and closes its
	// transfer.
	disablePeer(p exchange.PeerAddress) error
}

// liveDeps is the production [deps] of a manager: its registry and its
// BDX responder.
type liveDeps struct{ m *Manager }

func (d liveDeps) updatable(only *client.Node) []prepared { return d.m.registryUpdatable(only) }

func (d liveDeps) products() []product { return d.m.registryProducts() }

func (d liveDeps) nodesPresent() func(exchange.PeerAddress) bool { return d.m.registryPresence() }

func (d liveDeps) nodePresent(p exchange.PeerAddress) bool { return d.m.nodeAt(p) != nil }

func (d liveDeps) nodeBasicInformation(p exchange.PeerAddress) (basicinfo.State, bool) {
	return d.m.registryBasicInformationOf(p)
}

func (d liveDeps) nodeOTARequestor(p exchange.PeerAddress) (endpoint datatype.EndpointNumber, vid datatype.VendorID, pid uint16, found, applicable bool) {
	return d.m.registryOTARequestor(p)
}

func (d liveDeps) announceProvider(ctx context.Context, a *announcements, p exchange.PeerAddress, endpoint datatype.EndpointNumber) error {
	return d.m.registryAnnounce(ctx, a, p, endpoint)
}

func (liveDeps) transferOf(p exchange.PeerAddress, r *bdx.Responder) bdxTransfer {
	s := responderSession(p, r)
	if s == nil {
		return nil // no typed nil in the interface
	}
	return s
}

func (d liveDeps) disablePeer(p exchange.PeerAddress) error { return d.m.responderDisable(p) }
