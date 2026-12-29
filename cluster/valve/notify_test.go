// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valve_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// notifyingHost is the test source with a change notifier.
type notifyingHost struct {
	*fakeHost
	cb func(context.Context)
}

func (n *notifyingHost) OnMatterValueChanged(cb func(context.Context)) func() {
	n.cb = cb
	return func() {}
}

// TestTheSourcesChangeReachesTheBridge: the server is a
// contract.ChangeNotifier over its source's — the route a pull server's
// change takes to a subscriber — and the change moves its data version.
func TestTheSourcesChangeReachesTheBridge(t *testing.T) {
	src := &notifyingHost{fakeHost: fullyObservedHost()}
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: src}))
	before := srv.MatterDataVersion()
	heard := false
	srv.OnMatterValueChanged(func(context.Context) { heard = true })
	if src.cb == nil {
		t.Fatal("the server did not subscribe to its source")
	}
	src.cb(context.Background())
	if !heard || srv.MatterDataVersion() == before {
		t.Errorf("heard %v, data version %d → %d", heard, before, srv.MatterDataVersion())
	}
}
