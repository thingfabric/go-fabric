// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// notifyingLock is the test source with a change notifier.
type notifyingLock struct {
	*fakeLockSource
	cb func(context.Context)
}

func (n *notifyingLock) OnMatterValueChanged(cb func(context.Context)) func() {
	n.cb = cb
	return func() {}
}

// TestTheSourcesChangeReachesTheBridge: the server is a
// contract.ChangeNotifier over its source's — the route a pull server's
// change takes to a subscriber. The data version the change moves is the
// endpoint's, not the server's: a DoorLock is never on the root or the
// Aggregator, the only endpoints whose servers' own versions the
// dispatcher reports (endpoint/dispatcher.go, ownDataVersion); that it
// moves exactly once is bridge's TestHostChangeAdvancesOnceOnAHandOffServer.
func TestTheSourcesChangeReachesTheBridge(t *testing.T) {
	src := &notifyingLock{fakeLockSource: &fakeLockSource{}}
	srv := mustServer(lock.New(context.Background(), lock.Config{Version: versiontest.Profile(), Source: src}))
	heard := false
	srv.OnMatterValueChanged(func(_ context.Context) { heard = true })
	if src.cb == nil {
		t.Fatal("the server did not subscribe to its source")
	}
	src.cb(context.Background())
	if !heard {
		t.Error("the source's change did not reach the listener")
	}
}
