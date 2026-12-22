// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// The reachability signals the bridge hands the node's recorders through
// the pairing sink (internal/pairsignal; notes/reads/2026-12-14-fact-reachability-report.md
// §1.1, §2.1): a subscription's establishment, its acknowledged reports
// and its end with the reason only the reporter knows, a fabric's
// teardown before it closes anything, and the operational record's
// publication. Each is a no-op without a recorder.

// signalSubscriptionEstablished hands the recorder subID's negotiated
// intervals once its SubscribeResponse went out, or once a former
// subscription re-established after a restart reports (cause
// "reestablished"); requestedMax is the subscriber's ceiling.
func (b *Bridge) signalSubscriptionEstablished(subID uint32, requestedMax uint16, cause string) {
	if !b.pairSignalsOn() {
		return
	}
	m := b.subscriptionManagerLocked()
	if m == nil {
		return
	}
	sub, err := m.Get(subID)
	if err != nil {
		return
	}
	all, parts := partsListCoverage(sub.AttributePaths)
	b.pairSignal(pairsignal.Event{
		Kind: pairsignal.SubscriptionEstablished, SubscriptionID: subID, FabricIndex: uint8(sub.FabricIndex),
		PeerNodeID: uint64(sub.PeerNodeID), SessionID: uint16(sub.CurrentSessionID()),
		MinInterval: sub.MinIntervalFloor, MaxInterval: sub.MaxIntervalCeiling, RequestedMax: requestedMax,
		Duration: sub.SendInterval(), Cause: cause, Wildcard: wildcardEndpointPath(sub.AttributePaths),
		AllParts: all, Parts: parts,
	})
}

// partsListCoverage is which Descriptor PartsLists paths cover: every
// endpoint's (a path without an endpoint whose cluster and attribute
// admit it), or the endpoints a concrete path names — a cluster wildcard
// or the Descriptor, and an attribute wildcard or PartsList. Only such a
// subscription is sent a composition change by report.
func partsListCoverage(paths []im.ConcreteAttributePath) (all bool, endpoints []uint16) {
	for _, p := range paths {
		if (p.HasCluster && p.Cluster != descdef.ClusterID) || (p.HasAttribute && p.Attribute != descdef.AttrPartsList) {
			continue
		}
		if !p.HasEndpoint {
			return true, nil
		}
		endpoints = addEndpoint(endpoints, p.Endpoint)
	}
	return false, endpoints
}

// wildcardEndpointPath reports an attribute path without an endpoint:
// such a subscription receives a new endpoint's attributes without a
// request (fact note §E.3: the dirty set is processed against the
// subscription's own request).
func wildcardEndpointPath(paths []im.ConcreteAttributePath) bool {
	for _, p := range paths {
		if !p.HasEndpoint {
			return true
		}
	}
	return false
}

// signalSubscription hands the recorder a subscription signal of kind
// with its cause and count.
func (b *Bridge) signalSubscription(kind pairsignal.Kind, subID uint32, cause string, count int) {
	if !b.pairSignalsOn() {
		return
	}
	b.pairSignal(pairsignal.Event{Kind: kind, SubscriptionID: subID, Cause: cause, Count: count})
}

// resolvedFabric is the fabric the adapter's responder resolved the
// Sigma1's destination identifier to, 0 for none (a Sigma1 it refused
// leaves the responder without an identity).
func (a *CaseAdapter) resolvedFabric() datatype.FabricIndex {
	r := a.snapshotResponder()
	if r == nil {
		return 0
	}
	fi, _, ok := r.SessionIdentity()
	if !ok {
		return 0
	}
	return fi
}

// markPeerCancel names the subscriber's replacement as the end reason of
// every subscription of m that match selects, before a call that may end
// them for good (a KeepSubscriptions=false teardown, a same-session
// re-subscribe); the returned undo takes the mark back from each one the
// call left alive (one still priming is not the peer's yet). Without a
// recorder it does nothing.
func (b *Bridge) markPeerCancel(m *subscription.Manager, match func(subscription.Info) bool) (undo func()) {
	if !b.pairSignalsOn() {
		return func() {}
	}
	var ids []uint32
	for _, info := range m.Snapshot() {
		if match(info) {
			ids = append(ids, info.ID)
			b.signalSubscription(pairsignal.SubscriptionEnding, info.ID, "peer-cancel", 0)
		}
	}
	return func() {
		for _, id := range ids {
			if _, err := m.Get(id); err == nil {
				b.signalSubscription(pairsignal.SubscriptionEnding, id, "", 0)
			}
		}
	}
}

// signalFabricClosing tells the recorder that fabricIndex's subscriptions
// and sessions close next, and why ("removed", "noc-updated").
func (b *Bridge) signalFabricClosing(fabricIndex datatype.FabricIndex, cause string) {
	b.pairSignal(pairsignal.Event{Kind: pairsignal.FabricClosing, FabricIndex: uint8(fabricIndex), Cause: cause})
}

// signalDNSSD tells the recorder that fabricIndex's operational record
// instance was published or withdrawn (cause).
func (b *Bridge) signalDNSSD(fabricIndex datatype.FabricIndex, cause, instance string) {
	b.pairSignal(pairsignal.Event{Kind: pairsignal.DNSSD, FabricIndex: uint8(fabricIndex), Cause: cause, Instance: instance})
}
