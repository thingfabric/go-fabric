// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"errors"
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// TestAnAnnouncementToAClosedNodeIsNoFailure: what closed under the announcement,
// the node on its removal included, is not recorded as a device that failed.
func TestAnAnnouncementToAClosedNodeIsNoFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want int
	}{
		{exchange.ErrSessionClosed, 0},
		{peer.ErrClosed, 0},
		{fmt.Errorf("invoke: %w", client.ErrClosed), 0},
		{errors.New("refused"), 1},
	} {
		m, got := newManagerRig(t, nil).m, 0
		m.SetSignals(func(pairsignal.Event) { got++ })
		m.logAnnouncement(t.Context(), exchange.PeerAddress{FabricIndex: 1, NodeID: 2}, tc.err)
		if got != tc.want {
			t.Errorf("%v: %d signals, want %d", tc.err, got, tc.want)
		}
	}
}
