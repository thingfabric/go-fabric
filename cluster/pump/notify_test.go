// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package pump_test

import (
	"context"
	"testing"

	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/pump"
)

// notifyingDevice is the test source with a change notifier.
type notifyingDevice struct {
	*device
	cb func(context.Context)
}

func (n *notifyingDevice) OnMatterValueChanged(cb func(context.Context)) func() {
	n.cb = cb
	return func() {}
}

// TestTheSourcesChangeReachesTheBridge: the server is a
// contract.ChangeNotifier over its source's — the route a pull server's
// change takes to a subscriber — and the change moves its data version.
func TestTheSourcesChangeReachesTheBridge(t *testing.T) {
	src := &notifyingDevice{device: &device{}}
	srv, err := pump.New(pump.Config{Version: versiontest.Profile(), Source: src, Features: pumpdef.FeatureConstantSpeed})
	if err != nil {
		t.Fatal(err)
	}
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
