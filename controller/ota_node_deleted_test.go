// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/internal/controllerseam"
)

// TestOTAForgetsANodeTheRegistryDeleted: a node the registry deletes is
// forgotten by the update manager at once — its queued update leaves the
// queue without an event, as matter.js's #forgetPeer and #dequeueIfGone
// end it (SoftwareUpdateManager.ts:312-341, :1342-1353, the contract
// :2319-2324 at effbe2151). Erase deletes the node inside the registry's
// fabric operation; the manager reaches no host callback from there, so a
// host callback that starts a registry operation (here ForDevice, which
// takes the operation lock) could not hang it either.
func TestOTAForgetsANodeTheRegistryDeleted(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	var hold sync.Once
	var reg *client.Registry
	failed := make(chan exchange.PeerAddress, 4)
	r := newOTARig(t, func(o *controller.OTAConfig) {
		hooksOf(o).Script.QueryImage = func(exchange.PeerAddress, otasoftwareupdateprovider.QueryImageRequest) (controllerseam.QueryImageScript, bool) {
			hold.Do(func() {
				close(entered)
				<-release
			})
			return controllerseam.QueryImageScript{}, false
		}
		hooksOf(o).OnUpdateFailed = func(p exchange.PeerAddress) {
			// ForDevice takes the registry's fabric-operation lock: inside
			// the operation this call would wait for itself (the synchronous
			// wiring hung here to the test's timeout).
			_, _ = reg.ForDevice(context.Background(), client.Device{InstanceID: "probe-2B4E"}, "")
			failed <- p
		}
	})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	reg = r.c.Registry()
	peer := r.peer(t)
	r.storeImage(t, 2)
	r.run(t, func(ctx context.Context) error {
		_, err := r.c.SoftwareUpdates().AddUpdateConsent(ctx, peer, softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2})
		return err
	})
	r.run(t, func(ctx context.Context) error {
		select {
		case <-entered:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if len(r.c.SoftwareUpdates().QueuedUpdates()) == 0 {
		t.Fatal("no queued update before the erase: the test shows nothing")
	}
	r.run(t, func(ctx context.Context) error { reg.Erase(ctx); return nil })
	r.eventually(t, "the deleted node's queued update left the queue", func() bool {
		for _, u := range r.c.SoftwareUpdates().QueuedUpdates() {
			if u.Peer == peer {
				return false
			}
		}
		return true
	})
	if r.c.SoftwareUpdates().HasConsent(peer, 0) {
		t.Fatal("the deleted node keeps its consent")
	}
	select {
	case got := <-failed:
		t.Fatalf("OnUpdateFailed for %v: the deleted node's update ends without an event", got)
	default:
	}
}
