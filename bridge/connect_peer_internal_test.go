// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// connectPeerForTest reaches the node peerNodeID on fabricIndex through
// the bridge's CASE initiator — a live session of any transport, else CASE
// over UDP — within [peerConnectTimeout]: the initiator path the
// re-establishment of former subscriptions runs, driven directly.
func connectPeerForTest(ctx context.Context, b *Bridge, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (*PeerSession, error) {
	ctx, cancel := clock.WithTimeout(ctx, b.clk(), peerConnectTimeout)
	defer cancel()
	link, err := b.connectPeer(ctx, fabricIndex, peerNodeID)
	if err != nil {
		return nil, err
	}
	return &PeerSession{b: b, link: link}, nil
}

// initiatorOtaConnector is a [core.OTAProviderConnector] over
// [connectPeerForTest].
type initiatorOtaConnector struct{ b *Bridge }

func (c initiatorOtaConnector) ConnectOTAProvider(ctx context.Context, fabricIndex datatype.FabricIndex, providerNodeID datatype.NodeID) (core.OTAProviderSession, error) {
	s, err := connectPeerForTest(ctx, c.b, fabricIndex, providerNodeID)
	if err != nil {
		return nil, err
	}
	return s, nil
}
