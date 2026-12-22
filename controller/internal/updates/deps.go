// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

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

// deps is what the manager reaches outside its own state: its update
// check and product query, the registry's view of a peer's node, the
// AnnounceOTAProvider invoke and the BDX responder's "ota" transfers. The
// manager runs on [liveDeps]; a test replaces single operations before the
// manager runs, as matter.js's OtaTest replaces BdxProtocol.sessionFor,
// disablePeerForScope and announceOtaProvider (review #84).
type deps interface {
	// checkUpdates is a timer's update check (checkForUpdates).
	checkUpdates(ctx context.Context) error
	// queryProducts is QueryUpdates' product query (queryUpdates).
	queryProducts(ctx context.Context, only *client.Node, includeStored bool) ([]softwareupdate.PeerUpdate, bool, error)
	// observeEvent sees every event emit queues, on the emitting goroutine,
	// before the observers take it — for an UpdateTransferProgress with
	// m.mu held, so it must not call into the manager.
	observeEvent(ev softwareupdate.UpdateEvent)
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
	// transferOf is the node's running "ota" transfer on r, nil without.
	transferOf(p exchange.PeerAddress, r *bdx.Responder) bdxTransfer
	// admissionOf is the node's running "ota" transfer on r for the
	// admission of a query, nil without. It runs with m.mu held.
	admissionOf(p exchange.PeerAddress, r *bdx.Responder) mattercore.OTATransfer
	// disablePeer disables the node for the "ota" scope and closes its
	// transfer.
	disablePeer(p exchange.PeerAddress) error
}

// liveDeps is the production [deps] of a manager: its registry and its
// BDX responder.
type liveDeps struct{ m *Manager }

func (d liveDeps) checkUpdates(ctx context.Context) error { return d.m.checkForUpdates(ctx) }

func (d liveDeps) queryProducts(ctx context.Context, only *client.Node, includeStored bool) ([]softwareupdate.PeerUpdate, bool, error) {
	return d.m.queryUpdates(ctx, only, includeStored)
}

func (liveDeps) observeEvent(softwareupdate.UpdateEvent) {}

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

func (liveDeps) admissionOf(p exchange.PeerAddress, r *bdx.Responder) mattercore.OTATransfer {
	s := responderSession(p, r)
	if s == nil {
		return nil // no typed nil in the interface
	}
	return s
}

func (d liveDeps) disablePeer(p exchange.PeerAddress) error { return d.m.responderDisable(p) }
