// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package subscription

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestGrantedMaxIntervalIsAtLeastTwoSeconds: the granted MaxInterval is never below 2 s, whatever
// MaxIntervalCeiling the subscriber asked for, and the reports are sent no faster than every 2 s. Mirrors
// matter.js packages/node/src/node/server/ServerSubscription.ts at 2fc8945be: MIN_INTERVAL = Seconds(2) (:72),
// the configured minimum never below it (:110), #genericMaxInterval raising the granted MaxInterval to it
// (:329-346, called with that minimum at :187-191) and #determineSendingIntervals the send interval (:288-293).
func TestGrantedMaxIntervalIsAtLeastTwoSeconds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		floor, ceiling, wantMax uint16
	}{
		{0, 0, 2},
		{0, 1, 2},
		{1, 1, 2},
		{0, 2, 2},
		{0, 3, 3},
		{3, 3, 3},
	} {
		m := newTestManager(Config{Version: versiontest.Profile()})
		sub, err := m.Subscribe(SubscribeArgs{FabricIndex: 1, PeerNodeID: 1, SessionID: 1, MinIntervalFloor: tc.floor, MaxIntervalCeiling: tc.ceiling})
		if err != nil {
			t.Fatalf("floor %d ceiling %d: %v", tc.floor, tc.ceiling, err)
		}
		if sub.MaxIntervalCeiling != tc.wantMax {
			t.Errorf("floor %d ceiling %d: granted MaxInterval %d s, want %d s", tc.floor, tc.ceiling, sub.MaxIntervalCeiling, tc.wantMax)
		}
		if got := sub.SendInterval(); got < 2*time.Second {
			t.Errorf("floor %d ceiling %d: send interval %v, want at least 2s", tc.floor, tc.ceiling, got)
		}
	}
}
