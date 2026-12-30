// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts (matter.js) — pin lifts are followed function by function.

// The registry's view of a peer and the node events the manager follows.

package updates

import (
	"context"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// presence reports, for a peer, whether a node has its address now — the
// question of #peerOf (SoftwareUpdateManager.ts:599-602 at 2fc8945be),
// answered from one read of the registry, so the queue run asks it with
// m.mu held without reaching into the registry. Called without m.mu.
func (m *Manager) presence() func(exchange.PeerAddress) bool { return m.deps.nodesPresent() }

// registryPresence is presence from one read of the registry (liveDeps).
func (m *Manager) registryPresence() func(exchange.PeerAddress) bool {
	present := map[exchange.PeerAddress]bool{}
	for _, n := range m.cfg.Registry.Nodes() {
		if p, ok := n.PeerAddress(); ok {
			present[p] = true
		}
	}
	return func(p exchange.PeerAddress) bool { return present[p] }
}

// peerPresent reports whether a node has p's address now, by one lookup
// (#peerOf, SoftwareUpdateManager.ts:599-602 at 2fc8945be). Called without
// m.mu.
func (m *Manager) peerPresent(p exchange.PeerAddress) bool { return m.deps.nodePresent(p) }

// basicInformationOf is the node's cached Basic Information, false while
// no node has the address or its cache holds none (#basicInformationOf,
// SoftwareUpdateManager.ts:604-607 at 2fc8945be). Called without m.mu.
func (m *Manager) basicInformationOf(p exchange.PeerAddress) (basicinfo.State, bool) {
	return m.deps.nodeBasicInformation(p)
}

// registryBasicInformationOf is basicInformationOf from the registry's
// node (liveDeps).
func (m *Manager) registryBasicInformationOf(p exchange.PeerAddress) (basicinfo.State, bool) {
	n := m.nodeAt(p)
	if n == nil {
		return basicinfo.State{}, false
	}
	return basicInformation(n)
}

// softwareVersionOf is the software version of the node's cached Basic
// Information (#softwareVersionOf, SoftwareUpdateManager.ts:609-612 at
// 2fc8945be). Called without m.mu.
func (m *Manager) softwareVersionOf(p exchange.PeerAddress) (uint32, bool) {
	st, ok := m.basicInformationOf(p)
	return st.SoftwareVersion, ok
}

// otaEndpointFor resolves the target of a consent, or says why there is none:
// ErrNoNode, [ErrMismatch]. A node that takes no updates now is not compared.
// Call it without m.mu, it reads the registry.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1569-1588
// at 2fc8945be (#otaEndpointFor).
func (m *Manager) otaEndpointFor(p exchange.PeerAddress, t softwareupdate.Target) (endpoint datatype.EndpointNumber, applicable bool, err error) {
	endpoint, vid, pid, found, applicable := m.deps.nodeOTARequestor(p)
	switch {
	case !found:
		return 0, false, fmt.Errorf("%w: %s", softwareupdate.ErrNoNode, peerString(p))
	case !applicable:
		return 0, false, nil
	case vid != t.VendorID || pid != t.ProductID:
		return 0, false, fmt.Errorf("%w: %s", softwareupdate.ErrMismatch, peerString(p))
	}
	return endpoint, true, nil
}

// registryOTARequestor is the node's OTA requestor endpoint, vendor and
// product from the registry's node (liveDeps): found is false while no node
// has the address, applicable false while the node takes no updates.
func (m *Manager) registryOTARequestor(p exchange.PeerAddress) (endpoint datatype.EndpointNumber, vid datatype.VendorID, pid uint16, found, applicable bool) {
	n := m.nodeAt(p)
	if n == nil {
		return 0, 0, 0, false, false
	}
	d, ok := updatableNode(n, m.log)
	if !ok {
		return 0, 0, 0, true, false
	}
	m.observe(d)
	return d.endpoint, datatype.VendorID(d.vendorID), d.productID, true, true
}

// announceTo sends AnnounceOTAProvider with reason UpdateAvailable to the
// node's requestor endpoint under ctx, the announcement's abort.
func (m *Manager) announceTo(ctx context.Context, a *announcements, p exchange.PeerAddress, endpoint datatype.EndpointNumber) error {
	return m.deps.announceProvider(ctx, a, p, endpoint)
}

// registryAnnounce is announceTo through the registry's node (liveDeps).
func (m *Manager) registryAnnounce(ctx context.Context, a *announcements, p exchange.PeerAddress, endpoint datatype.EndpointNumber) error {
	n := m.nodeAt(p)
	if n == nil {
		return fmt.Errorf("%w: %s", softwareupdate.ErrNoNode, peerString(p))
	}
	return a.announceOtaProvider(ctx, n, endpoint, announceUpdateAvailable)
}

// product is a vendor's product.
type product struct {
	vid datatype.VendorID
	pid uint16
}

// registryProducts is products through the registry (liveDeps).
func (m *Manager) registryProducts() []product {
	var out []product
	for _, n := range m.cfg.Registry.Nodes() {
		if st, ok := basicInformation(n); ok {
			out = append(out, product{st.VendorId, st.ProductId})
		}
	}
	return out
}

// basicInformation is the node's BasicInformation from its image, false
// without one.
func basicInformation(n *client.Node) (basicinfo.State, bool) {
	ep := n.Endpoint(0)
	if ep == nil {
		return basicinfo.State{}, false
	}
	c := ep.Cluster(basicinfo.ClusterID)
	if c == nil || !c.Ready() {
		return basicinfo.State{}, false
	}
	st, _ := basicinfo.StateFrom(c)
	return st, true
}

// prepared is the identity of a node that takes an update now, what
// #preparePeerForUpdate results in.
type prepared struct {
	endpoint              datatype.EndpointNumber
	peer                  exchange.PeerAddress
	vendorID, productID   uint16
	softwareVersion       uint32
	softwareVersionString string
}

// registryUpdatable are the registry's nodes that take an update now
// (liveDeps).
func (m *Manager) registryUpdatable(only *client.Node) []prepared {
	var out []prepared
	for _, n := range m.cfg.Registry.Nodes() {
		if only != nil && n != only {
			continue
		}
		if d, ok := updatableNode(n, m.log); ok {
			out = append(out, d)
		}
	}
	return out
}

// updatableNode is n's identity, false while it takes no updates; with
// [Manager.observe] it is #preparePeerForUpdate
// (SoftwareUpdateManager.ts:946-992 at 2fc8945be).
func updatableNode(n *client.Node, log *slog.Logger) (prepared, bool) {
	ota, ok := peerApplicableForUpdate(n, log)
	if !ok {
		return prepared{}, false
	}
	st, _ := basicInformation(n)
	return prepared{
		endpoint: ota.endpoint, peer: ota.peer, vendorID: uint16(st.VendorId), productID: st.ProductId,
		softwareVersion: st.SoftwareVersion, softwareVersionString: st.SoftwareVersionString,
	}, true
}

// observe follows the node's software version, its StartUp event and its
// subscription from now on.
func (m *Manager) observe(p prepared) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, seen := m.observed[p.peer]; !seen {
		m.observed[p.peer] = p.softwareVersion
		m.touchLocked(p.peer)
	}
}

// NodeChanged, NodeEvent and NodeSubscription are the node events the
// manager observes a node through once it prepared it for an update —
// softwareVersion$Changed, startUp and subscriptionStatusChanged
// (SoftwareUpdateManager.ts:964-990 at 2fc8945be). The controller feeds
// them from its observers of every node (client.Registry.OnNode…).

// NodeChanged takes a change of the node's image — every applied read or
// report, whichever attribute it changed. Beside softwareVersion$Changed,
// a kept update that no longer applies to the node's Basic Information —
// its vendorId or productId changed, or it runs the update's version or a
// higher one — is withdrawn, by the rule the restore applies
// (stillApplies; BD-Matter-OTAManager-KnownUpdatesKept).
func (m *Manager) NodeChanged(n *client.Node) {
	m.versionMaybeChanged(n)
	if p, ok := n.PeerAddress(); ok {
		if st, ok := basicInformation(n); ok {
			m.basicInformationChanged(p, st)
		}
	}
}

// NodeEvent takes an event the node reported.
func (m *Manager) NodeEvent(n *client.Node, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, value any) {
	if endpoint != 0 || cluster != basicinfo.ClusterID || event != basicinfo.EventStartUp {
		return
	}
	ev, ok := value.(basicinfo.StartUpEvent)
	if !ok {
		return
	}
	if p, ok := n.PeerAddress(); ok && m.isObserved(p) {
		m.onSoftwareVersionChanged(p, ev.SoftwareVersion, true)
	}
}

// NodeSubscription takes a change of the node's subscription.
func (m *Manager) NodeSubscription(n *client.Node, active bool) {
	if !active {
		return
	}
	if p, ok := n.PeerAddress(); ok && m.isObserved(p) {
		m.onSubscribedAfterApply(p, n)
	}
}

// SetProvider names the provider's node id and endpoint, once the
// controller has built its provider (controller/ota.go openOTA). It may
// be called at any time; the announcements read the values it set under
// the manager's lock.
func (m *Manager) SetProvider(nodeID datatype.NodeID, endpoint datatype.EndpointNumber) {
	m.mu.Lock()
	m.cfg.ProviderNodeID, m.cfg.ProviderEndpoint = nodeID, endpoint
	m.mu.Unlock()
}

// provider is the provider's node id and endpoint SetProvider set.
func (m *Manager) provider() (nodeID datatype.NodeID, endpoint datatype.EndpointNumber) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg.ProviderNodeID, m.cfg.ProviderEndpoint
}

// bdxResponder is the BDX responder SetBDX set; nil for none.
func (m *Manager) bdxResponder() *bdx.Responder {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bdxResponderLocked()
}

// bdxResponderLocked is bdxResponder for a caller that holds m.mu.
func (m *Manager) bdxResponderLocked() *bdx.Responder { return m.cfg.BDX }

func (m *Manager) isObserved(p exchange.PeerAddress) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.observed[p]
	return ok
}

// versionMaybeChanged feeds a changed software version to
// onSoftwareVersionChanged — softwareVersion$Changed
// (SoftwareUpdateManager.ts:964-969 at 2fc8945be).
func (m *Manager) versionMaybeChanged(n *client.Node) {
	p, ok := n.PeerAddress()
	if !ok {
		return
	}
	st, ok := basicInformation(n)
	if !ok {
		return
	}
	m.mu.Lock()
	last, seen := m.observed[p]
	changed := seen && last != st.SoftwareVersion
	if changed {
		m.observed[p] = st.SoftwareVersion
	}
	m.mu.Unlock()
	if changed {
		m.onSoftwareVersionChanged(p, st.SoftwareVersion, false)
	}
}
