// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// activeOperationalInstances collects the InstanceName of every
// operational (`_matter._tcp`) record currently published by noop.
func activeOperationalInstances(noop *mdns.Noop) map[string]bool {
	out := make(map[string]bool)
	active := noop.Active()
	for i := range active {
		if active[i].ServiceType == mdns.ServiceTypeOperational {
			out[active[i].InstanceName] = true
		}
	}
	return out
}

// TestWithdrawFabric_RemovesAnnouncedOperationalRecord verifies that
// [bridge.Bridge.WithdrawFabric] retracts the operational `_matter._tcp`
// instance a prior [bridge.Bridge.AnnounceFabric] published for the same
// (compressedFabricID, nodeID) identity. A republish alone cannot retire
// the record — the advertiser only re-announces what it still holds —
// so RemoveFabric and a NodeID-changing UpdateNOC both need the explicit
// withdraw. Mirrors matter.js DeviceAdvertiser.ts:87-114, :116-119 at
// 2fc8945be.
func TestWithdrawFabric_RemovesAnnouncedOperationalRecord(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		noop := mdns.NewNoop()
		b, err := bridge.New(emptySnapshotter, noop, bridge.Config{
			Version: versiontest.Profile(),
			Listen:  "127.0.0.1:0",
		}, nil)
		if err != nil {
			t.Fatalf("New: unexpected error: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		serveInMemory(t, b)
		bridge.SkipRequiredPortCheck(b)
		if err := b.Start(ctx); err != nil {
			t.Fatalf("Start: unexpected error: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer stopCancel()
			_ = b.Stop(stopCtx)
		})

		compressedID := [8]byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88}
		nodeID := uint64(0x0102030405060708)

		b.AnnounceFabric(ctx, 1, compressedID, datatype.NodeID(nodeID))
		svc := mdns.BuildOperationalService(mdns.OperationalServiceConfig{
			CompressedFabricID: compressedID,
			NodeID:             datatype.NodeID(nodeID),
		})
		if !activeOperationalInstances(noop)[svc.InstanceName] {
			t.Fatalf("AnnounceFabric: instance %q not found in Active() after publish", svc.InstanceName)
		}

		b.WithdrawFabric(ctx, 1, compressedID, datatype.NodeID(nodeID))
		if activeOperationalInstances(noop)[svc.InstanceName] {
			t.Errorf("WithdrawFabric: instance %q still present in Active() after withdraw", svc.InstanceName)
		}
	})
}

// TestWithdrawFabric_NeverAnnounced_NoPanic verifies that withdrawing an
// identity that was never announced (e.g. RemoveFabric racing a bridge
// restart before AnnounceFabric ran) does not panic — [mdns.Noop.Withdraw]
// returns [mdns.ErrServiceNotFound] for that case, and [bridge.Bridge.
// WithdrawFabric] answers nil: the instance is not published.
func TestWithdrawFabric_NeverAnnounced_NoPanic(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		noop := mdns.NewNoop()
		b, err := bridge.New(emptySnapshotter, noop, bridge.Config{
			Version: versiontest.Profile(),
			Listen:  "127.0.0.1:0",
		}, nil)
		if err != nil {
			t.Fatalf("New: unexpected error: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		serveInMemory(t, b)
		bridge.SkipRequiredPortCheck(b)
		if err := b.Start(ctx); err != nil {
			t.Fatalf("Start: unexpected error: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer stopCancel()
			_ = b.Stop(stopCtx)
		})

		// No AnnounceFabric call preceded this — must not panic.
		if err := b.WithdrawFabric(ctx, 1, [8]byte{0xAA, 0xBB}, 0xDEADBEEF); err != nil {
			t.Errorf("WithdrawFabric of an identity never announced: %v, want nil", err)
		}
	})
}

// failingAdvertiser is an [mdns.Advertiser] that refuses every publish
// and withdraw with errAdvertiser.
type failingAdvertiser struct{ *mdns.Noop }

var errAdvertiser = errors.New("advertiser refuses")

func (*failingAdvertiser) Publish(context.Context, mdns.Service, mdns.BroadcastEvent) error {
	return errAdvertiser
}

func (*failingAdvertiser) Withdraw(context.Context, string, string) error { return errAdvertiser }

// TestAnnounceAndWithdrawFabricReturnThePublisherError: a publish or
// withdraw the advertiser refuses reaches the caller of
// [bridge.Bridge.AnnounceFabric] and [bridge.Bridge.WithdrawFabric], as
// [bridge.Bridge.AnnounceCommissioning]'s does.
func TestAnnounceAndWithdrawFabricReturnThePublisherError(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, err := bridge.New(emptySnapshotter, &failingAdvertiser{mdns.NewNoop()}, bridge.Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := t.Context()
		if err := b.AnnounceFabric(ctx, 1, [8]byte{0x01}, 0x11); !errors.Is(err, errAdvertiser) {
			t.Errorf("AnnounceFabric: %v, want the advertiser's error", err)
		}
		if err := b.WithdrawFabric(ctx, 1, [8]byte{0x01}, 0x11); !errors.Is(err, errAdvertiser) {
			t.Errorf("WithdrawFabric: %v, want the advertiser's error", err)
		}
	})
}
