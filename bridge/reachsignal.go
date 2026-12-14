// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// The reachability signals the bridge hands the node's recorders through
// the pairing sink (internal/pairsignal; notes/reads/2026-12-14-fact-reachability-report.md
// §1.1, §2.1): a subscription's establishment, its acknowledged reports
// and its end with the reason only the reporter knows, a fabric's
// teardown before it closes anything, and the operational record's
// publication. Each is a no-op without a recorder.

// signalSubscriptionEstablished hands the recorder subID's negotiated
// intervals once its SubscribeResponse went out; requestedMax is the
// subscriber's ceiling.
func (b *Bridge) signalSubscriptionEstablished(subID uint32, requestedMax uint16) {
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
	b.pairSignal(pairsignal.Event{
		Kind: pairsignal.SubscriptionEstablished, SubscriptionID: subID, FabricIndex: uint8(sub.FabricIndex),
		PeerNodeID: uint64(sub.PeerNodeID), SessionID: uint16(sub.CurrentSessionID()),
		MinInterval: sub.MinIntervalFloor, MaxInterval: sub.MaxIntervalCeiling, RequestedMax: requestedMax,
		Duration: sub.SendInterval(),
	})
}

// signalSubscription hands the recorder a subscription signal of kind
// with its cause and count.
func (b *Bridge) signalSubscription(kind pairsignal.Kind, subID uint32, cause string, count int) {
	if !b.pairSignalsOn() {
		return
	}
	b.pairSignal(pairsignal.Event{Kind: kind, SubscriptionID: subID, Cause: cause, Count: count})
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
