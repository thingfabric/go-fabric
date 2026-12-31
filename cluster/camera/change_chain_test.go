// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"testing"

	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestChangesFormAChain: the sessions and the connections, lists the host and the
// commands change, are told in the order they were stored.
func TestChangesFormAChain(t *testing.T) {
	t.Parallel()
	provider, _ := newProvider(t, nil)
	paritytest.ChangesFormAChain(t, "camera.Provider", provider, 100, func(i int) {
		id := uint16(i%6 + 1)
		if i%3 == 2 {
			provider.RemoveSession(t.Context(), id)
			return
		}
		if err := provider.UpsertSession(t.Context(), hostSession(id, 1)); err != nil {
			t.Error(err)
		}
	})
	push, _ := newPush(t)
	paritytest.ChangesFormAChain(t, "camera.PushTransport", push, 50, func(int) {
		resp, err := push.MatterInvoke(peer(1, 0x55), padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: motionOptions()})
		if err != nil {
			t.Error(err)
			return
		}
		id := resp.(padef.AllocatePushTransportResponse).TransportConfiguration.ConnectionId
		if _, err := push.MatterInvoke(peer(1, 0x55), padef.CmdDeallocatePushTransport, padef.DeallocatePushTransportRequest{ConnectionId: id}); err != nil {
			t.Error(err)
		}
	})
}
