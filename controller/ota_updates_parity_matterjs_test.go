// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	otareq "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/node"
)

// The cases of OtaTest (packages/node/test/behaviors/ota/OtaTest.ts at
// effbe2151) that need a device beside the update manager: a stored image
// that travels, the ways a node leaves, and the device's restart after it
// applied. The queue's own cases are the manager's
// (controller/internal/updates).

func (r *otaRig) forceUpdate(t *testing.T, version uint32) {
	t.Helper()
	r.run(t, func(ctx context.Context) error {
		return r.c.SoftwareUpdates().ForceUpdate(ctx, r.peer(t), softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: version})
	})
}

// TestOTATransfersAStoredLocalImageParity ports OtaTest.ts:3875, "offers
// and transfers a stored local image once test images are enabled": the
// check reports the newer local image, not the stored production one, and
// the device downloads and runs it. matter.js's one switch is two here
// (BD-Matter-OTAManager-LocalImagesOwnGate).
func TestOTATransfersAStoredLocalImageParity(t *testing.T) {
	t.Parallel()
	r := newOTARig(t, func(o *controller.OTAConfig) { o.AllowTestImages, o.AllowLocalImages = true, true })
	r.storeImageAs(t, 2, softwareupdate.ModeProd)
	r.storeImageAs(t, 3, softwareupdate.ModeLocal)
	var found []softwareupdate.PeerUpdate
	r.run(t, func(ctx context.Context) (err error) {
		found, err = r.c.SoftwareUpdates().QueryUpdates(ctx, nil, true)
		return err
	})
	if len(found) != 1 || found[0].Info.SoftwareVersion != 3 || found[0].Info.Source != dcl.SourceLocal {
		t.Fatalf("the check found %+v, want version 3 from local", found)
	}
	r.forceUpdate(t, 3)
	r.eventually(t, "the update done", r.updateDone)
	statuses, _, failed := r.snapshot()
	if failed != 0 || !slices.Equal(statuses, wantPushStatuses) {
		t.Fatalf("statuses %v (%d failed), want %v", statuses, failed, wantPushStatuses)
	}
	if v, _ := r.dev.Node().Root().BasicInformation.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0009); v != uint32(3) {
		t.Fatalf("device SoftwareVersion %v, want 3", v)
	}
}

// TestOTAForgetsANodeHoweverItLeaves ports the three ways of
// OtaTest.ts:6048, "drops all OTA state of a node that ${how}, without an
// event, and announces the next update": each of them reaches the update
// manager, whose cleanup is TestManagerNodeGoneParity's.
func TestOTAForgetsANodeHoweverItLeaves(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		how   string
		leave func(t *testing.T, r *otaRig)
	}{
		{"is deleted", func(t *testing.T, r *otaRig) {
			t.Helper()
			r.run(t, func(ctx context.Context) error { return r.c.Registry().Forget(ctx, r.n) })
		}},
		{"is decommissioned", func(t *testing.T, r *otaRig) {
			t.Helper()
			r.run(t, func(ctx context.Context) error { return r.c.Registry().Decommission(ctx, r.n) })
		}},
		{"leaves the fabric", func(t *testing.T, r *otaRig) {
			t.Helper()
			if err := r.dev.Act(func(n *node.Node) error {
				n.Root().BasicInformation.EmitLeave(context.Background(), 1)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.how, func(t *testing.T) {
			t.Parallel()
			// The device answers the announcement and queries an hour later,
			// so its update stays announced while it leaves.
			later := time.Hour
			r := newOTARigHarness(t, nil, &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota"), AnnouncedUpdateQueryDelay: later}, true)
			r.storeImage(t, 2)
			p := r.peer(t)
			mgr := r.c.SoftwareUpdates()
			r.run(t, func(ctx context.Context) error {
				_, err := mgr.QueryUpdates(ctx, nil, true)
				return err
			})
			r.forceUpdate(t, 2)
			if !mgr.HasConsent(p, 2) || len(mgr.QueuedUpdates()) != 1 || len(mgr.AvailableUpdates()) != 1 {
				t.Fatalf("consent %v, queued %v, found %v before the node leaves: the test shows nothing",
					mgr.HasConsent(p, 2), mgr.QueuedUpdates(), mgr.AvailableUpdates())
			}
			tc.leave(t, r)
			r.eventually(t, "the manager forgot the node", func() bool {
				return !mgr.HasConsent(p, 0) && len(mgr.QueuedUpdates()) == 0 && len(mgr.AvailableUpdates()) == 0
			})
			if n := r.c.Registry().Size(); n != 0 {
				t.Errorf("%d nodes left, want none", n)
			}
			if _, done, failed := r.snapshot(); done != 0 || failed != 0 {
				t.Errorf("%d done, %d failed; want no event", done, failed)
			}
		})
	}
}

// subscriptionIDs are the ids of the controller's subscriptions.
func (r *otaRig) subscriptionIDs() []uint32 {
	subs := controller.PeerSubscriptions(r.c)
	ids := make([]uint32, 0, len(subs))
	for _, s := range subs {
		ids = append(ids, s.ID())
	}
	return ids
}

// applyThenRestart has the device apply version 2 and restart into it
// without a word to the controller, whose session with it is left open, and
// returns that session and the ids of its subscriptions. The rig's applier
// keeps the running version, so the new one comes with the restart.
func applyThenRestart(t *testing.T, persistSubscriptions bool) (r *otaRig, before *exchange.Session, subscriptions []uint32) {
	t.Helper()
	soon := time.Second
	r = newOTARigWith(t, nil, &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota"), AnnouncedUpdateQueryDelay: soon})
	r.storeImage(t, 2)
	r.forceUpdate(t, 2)
	r.eventually(t, "the device applying", func() bool {
		statuses, _, _ := r.snapshot()
		return slices.Contains(statuses, mattercore.OTAUpdateApplying)
	})
	r.eventually(t, "the requestor's restart pending", r.requestorIdle)
	// The reports of the update's states are answered before the silence:
	// one cut in the middle would end the subscription by itself.
	r.step(t, 5*time.Second)
	subscriptions = r.subscriptionIDs()
	r.isolate(true)
	r.run(t, r.dev.Stop)
	sessions := controller.PeerSessions(r.c, r.peer(t))
	if len(sessions) != 1 || len(subscriptions) != 1 {
		t.Fatalf("%d sessions and subscriptions %v before the return, want one each", len(sessions), subscriptions)
	}
	r.version.Store(2)
	prepare := func(n *node.Node) { n.Bridge().SetSubscriptionPersistence(persistSubscriptions) }
	r.prepare.Store(&prepare)
	r.isolate(false)
	r.run(t, r.dev.Start)
	r.eventually(t, "NotifyUpdateApplied", func() bool {
		statuses, _, _ := r.snapshot()
		return slices.Contains(statuses, mattercore.OTAUpdateDone)
	})
	return r, sessions[0], subscriptions
}

// step lets d pass second by second, the site quiet between two: one long
// step would fire the retransmissions of an exchange under way.
func (r *otaRig) step(t *testing.T, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for ; d > 0; d -= time.Second {
		if err := r.site.Step(ctx, min(d, time.Second)); err != nil {
			t.Fatal(err)
		}
	}
}

// TestOTARebootParity ports OtaTest.ts:889 and :998: a device that comes
// back from its apply on a session of its own ends the controller's older
// sessions with it (Mechanism A), and has its subscription replaced only
// when it does not feed it within the grace that follows (Mechanism B;
// RebootResubscribeArmer.ts:134-175 at effbe2151). matter.js counts the calls of
// handlePeerShutdown and closeForPeer; here the sessions and the
// subscription themselves are read.
func TestOTARebootParity(t *testing.T) {
	t.Parallel()
	t.Run("OTA reboot: closes older sessions and does not re-subscribe a device that feeds its subscription", func(t *testing.T) {
		t.Parallel()
		r, before, subscriptions := applyThenRestart(t, true)
		if slices.Contains(controller.PeerSessions(r.c, r.peer(t)), before) {
			t.Fatal("the session from before the restart is still open")
		}
		r.step(t, peer.RebootResubscribeGrace+time.Second)
		if got := r.subscriptionIDs(); !slices.Equal(got, subscriptions) || !r.n.SubscriptionActive() {
			t.Fatalf("subscriptions %v after the grace, want %v kept", got, subscriptions)
		}
		// The armer ends with its controller (rebootResubscribeArmer is
		// undefined after the stop, OtaTest.ts:991-993): a node it still waits
		// for leaves no return deadline running.
		const delay = 7*time.Hour + 13*time.Minute // no other timer's length
		deadline := peer.RebootReturnTimeout(delay)
		running := func() bool {
			return slices.ContainsFunc(r.site.Fake().Armed(), func(left time.Duration) bool {
				return left <= deadline && left > deadline-5*time.Minute
			})
		}
		if running() {
			t.Fatal("a timer of the deadline's length runs already")
		}
		controller.Armer(r.c).Arm(r.peer(t), delay)
		if !running() {
			t.Fatal("no return deadline runs for the armed node: the test shows nothing")
		}
		r.run(t, r.c.Close)
		if running() {
			t.Fatal("the return deadline outlived the controller")
		}
	})
	t.Run("OTA reboot: force re-subscribes (Mechanism B) when the subscription is not fed within the grace window", func(t *testing.T) {
		t.Parallel()
		r, _, subscriptions := applyThenRestart(t, false)
		r.step(t, peer.RebootResubscribeGrace-5*time.Second)
		if got := r.subscriptionIDs(); !slices.Equal(got, subscriptions) {
			t.Fatalf("subscriptions %v before the grace ended, want %v kept", got, subscriptions)
		}
		r.step(t, 6*time.Second)
		// matter.js's case ends here: the old one is closed. That a new one
		// follows is TestSubscribeOnASessionTheDeviceOpened's.
		if got := r.subscriptionIDs(); slices.Contains(got, subscriptions[0]) {
			t.Fatalf("subscriptions %v after the grace, want %v closed", got, subscriptions)
		}
	})
}

// TestSubscribeOnASessionTheDeviceOpened: after an OTA restart the only
// session left between the controller and the device is the one the device
// opened to its provider, and with subscription persistence off nothing of
// the device's own feeds the subscription. The controller's next
// SubscribeRequest goes out on that session and is served there: the
// priming report and the SubscribeResponse, a later change and the
// keep-alives all arrive on it. Mirrors matter.js
// packages/node/src/node/server/InteractionServer.ts:240-268 at effbe2151
// (one server takes the request of every session, whoever opened it) and
// packages/node/src/node/server/ServerSubscription.ts:931-938 (each report
// opens its exchange on the subscription's session).
func TestSubscribeOnASessionTheDeviceOpened(t *testing.T) {
	t.Parallel()
	r, _, before := applyThenRestart(t, false)
	r.step(t, peer.RebootResubscribeGrace+time.Second)
	r.eventually(t, "a new subscription", func() bool {
		got := r.subscriptionIDs()
		return len(got) == 1 && got[0] != before[0] && r.n.SubscriptionActive()
	})
	onDeviceSession := func(when string) {
		t.Helper()
		// The device's own session table holds none: what the
		// controller sends on is the session the device opened.
		if held := r.dev.Node().Sessions().Sessions(); len(held) != 0 {
			t.Fatalf("%s: the device's server holds sessions %+v; the test shows nothing", when, held)
		}
		if live := controller.PeerSessions(r.c, r.peer(t)); len(live) != 1 {
			t.Fatalf("%s: %d sessions with the device, want the one it opened", when, len(live))
		}
		if subs := r.dev.Node().Subscriptions().Snapshot(); len(subs) != 1 || subs[0].ID != r.subscriptionIDs()[0] {
			t.Fatalf("%s: the device holds subscriptions %+v, want the controller's %v", when, subs, r.subscriptionIDs())
		}
	}
	onDeviceSession("established")
	id := r.subscriptionIDs()

	const label = "after the restart"
	r.run(t, func(ctx context.Context) error { return r.dev.Node().SetNodeLabel(ctx, label) })
	r.eventually(t, "the change reported", func() bool {
		got, err := r.n.Endpoint(0).Cluster(basicinfo.ClusterID).Decoded(basicinfo.AttrNodeLabel)
		return err == nil && got == label
	})
	onDeviceSession("after a change")

	// Past two of the longest silences a subscription of this controller
	// admits, only the device's keep-alives hold it.
	sub := controller.PeerSubscriptions(r.c)[0]
	r.step(t, 2*sub.MaxInterval()+10*time.Second)
	if got := r.subscriptionIDs(); !slices.Equal(got, id) || !r.n.SubscriptionActive() {
		t.Fatalf("subscriptions %v after the keep-alives' time, want %v kept", got, id)
	}
	onDeviceSession("after the keep-alives")
}

// requestorIdle reports the device's OTA requestor in Idle.
func (r *otaRig) requestorIdle() bool {
	v, _ := r.dev.Node().Root().OTARequestor.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), otareq.AttrUpdateState)
	return v == uint8(otareq.UpdateStateIdle)
}
