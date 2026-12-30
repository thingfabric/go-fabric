// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription

import (
	"testing"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestMarkDirtyAfterCloseIsIgnored: a change that reaches a subscription
// after Close records nothing — the engine's tick must find no pending
// path on a closed subscription. The bridge's fan-out and a Close race in
// production, which is why the branch is otherwise only reached by
// timing; this pins it deterministically.
func TestMarkDirtyAfterCloseIsIgnored(t *testing.T) {
	t.Parallel()
	path := im.ConcreteAttributePath{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: 1, Cluster: 0x0006, Attribute: 0x0000}
	m := newTestManager(Config{Version: versiontest.Profile()})
	sub, err := m.Subscribe(SubscribeArgs{
		FabricIndex: 1, PeerNodeID: 1, SessionID: 1,
		MinIntervalFloor: 0, MaxIntervalCeiling: 3600,
		AttributePaths: []im.ConcreteAttributePath{path},
	})
	if err != nil {
		t.Fatal(err)
	}
	sub.close()
	sub.markDirty([]im.ConcreteAttributePath{path})
	sub.mu.Lock()
	defer sub.mu.Unlock()
	if len(sub.pendingDirty) != 0 {
		t.Fatalf("pendingDirty %v after Close, want none", sub.pendingDirty)
	}
}
