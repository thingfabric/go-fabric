// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridgetest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// newBridge starts a bridge on the loopback interface with an empty fleet,
// every port Start requires attached (bridgetest.AttachRequiredPortsUnenforcedACL). Everything here is public API plus
// endpointtest — the same construction a consumer outside this module
// writes.
func newBridge(t *testing.T) *bridge.Bridge {
	t.Helper()
	b := newUnstartedBridge(t)
	if _, err := bridgetest.AttachRequiredPortsUnenforcedACL(b); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(t.Context()); err != nil {
		t.Fatalf("bridge.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = b.Stop(ctx)
	})
	return b
}

// newUnstartedBridge builds a bridge on the loopback interface with an
// empty fleet and starts nothing.
func newUnstartedBridge(t *testing.T) *bridge.Bridge {
	t.Helper()
	b, err := bridge.New(
		endpointtest.NewEmptySnapshotter(),
		mdns.NewNoop(),
		bridge.Config{
			Version:    versiontest.Profile(),
			Listen:     "127.0.0.1:0",
			PreferIPv4: true,
		},
		nil,
	)
	if err != nil {
		t.Fatalf("bridge.New: %v", err)
	}
	return b
}

// TestAckPumpTick_EmitsNothingWithoutATracker pins the no-tracker case: the
// tick is safe to call on a bridge the host has not wired an AckTracker
// into yet — Start requires one, so such a bridge is not started — and
// reports that it emitted nothing.
func TestAckPumpTick_EmitsNothingWithoutATracker(t *testing.T) {
	t.Parallel()

	b := newUnstartedBridge(t)
	emitted, err := bridgetest.AckPumpTick(b, time.Now())
	if err != nil {
		t.Fatalf("AckPumpTick: %v", err)
	}
	if emitted != 0 {
		t.Errorf("emitted = %d, want 0 without an attached tracker", emitted)
	}
}

// TestAckPumpTick_NilBridge keeps the nil case an error rather than a panic
// inside the seam.
func TestAckPumpTick_NilBridge(t *testing.T) {
	t.Parallel()

	if _, err := bridgetest.AckPumpTick(nil, time.Now()); !errors.Is(err, bridgetest.ErrNoBridge) {
		t.Errorf("err = %v, want ErrNoBridge", err)
	}
}
