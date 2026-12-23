// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// TriggerReannounce announces the node's DNS-SD records now — for a host
// that observes a link change (interface up, address assigned) and should
// not wait for the advertiser's broadcast schedule. It forwards to the
// advertiser's TriggerReannounce (mdns.Responder.TriggerReannounce: one
// publication of every published service per interface, with the goodbyes
// of the addresses that left, matter.js MdnsServer.broadcast); mdns.Noop's
// is empty. The responder also follows the interfaces itself at
// [Network].InterfaceCheck.
func (n *Node) TriggerReannounce(ctx context.Context) {
	if n.advertiser != nil {
		n.advertiser.TriggerReannounce(ctx)
	}
}

// operationalConnected ends the operational broadcast of the fabric a CASE
// session opened on: matter.js's DeviceAdvertiser notifies the fabric's
// advertisement of the new session (DeviceAdvertiser.ts:114-129 at
// effbe2151), whose DefaultBroadcastSchedule stops at the first connection
// (broadcastAfterConnection Instant, MdnsAdvertiser.ts:230-231). The
// service keeps answering queries. mdns.Noop's ServiceConnected is empty.
func (n *Node) operationalConnected(fabricIndex datatype.FabricIndex) {
	a := n.advertiser
	if a == nil || n.caseIDs == nil || fabricIndex == 0 {
		return
	}
	compressedID, nodeID, ok := n.caseIDs.announceIdentity(fabricIndex)
	if !ok {
		return
	}
	instance, _, _ := strings.Cut(mdns.OperationalInstanceQName(compressedID, nodeID), ".")
	a.ServiceConnected(instance, mdns.ServiceTypeOperational)
}
