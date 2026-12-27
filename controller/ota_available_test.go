// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	basicinformation "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// TestOTAAvailableUpdateSurvivesAControllerRestart (go-fabric#733): the
// update a check found is listed by AvailableUpdates, kept in the
// controller's database, restored by the controller that comes back on
// it without a new check, and erased with it. A later check of the
// product that fails — its ledger unreachable — keeps it, with the
// failure, through QueryUpdates' own path.
func TestOTAAvailableUpdateSurvivesAControllerRestart(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	dev := site.AddDevice(fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.OTA = &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota"), Applier: newRigOTAApplier(t, false, func() *node.Node { return nil })}
	}})
	unreachable := &http.Client{Transport: failingTransport{}}
	images := softwareupdate.NewImages(softwareupdate.ImagesConfig{Ledger: &dcl.OTAVersions{
		Client: &dcl.Client{BaseURL: "https://ledger.invalid", HTTPClient: unreachable},
	}})
	image, err := otaimage.Create(otaimage.CreateOptions{
		VendorID: 0xFFF1, ProductID: 0x8001, SoftwareVersion: 2, SoftwareVersionString: "v2.0.0",
		Payload: bytes.Repeat([]byte{0x5A}, 1024),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := images.Store(t.Context(), image, softwareupdate.ModeProd, nil); err != nil {
		t.Fatal(err)
	}
	otaCfg := func() *controller.OTAConfig {
		return &controller.OTAConfig{Images: images, UpdateCheck: softwareupdate.CheckOnRequestOnly()}
	}
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{OTA: otaCfg()})
	run := func(fn func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := site.Run(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	var first *controller.Controller
	run(func(ctx context.Context) (err error) { first, err = controller.New(ctx, cfg); return err })
	var n *client.Node
	run(func(ctx context.Context) (err error) {
		n, err = first.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	})
	p, ok := n.PeerAddress()
	if !ok {
		t.Fatal("the paired node has no address")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := site.Eventually(ctx, "the default subscription", n.SubscriptionActive); err != nil {
		t.Fatal(err)
	}
	run(func(ctx context.Context) error {
		_, err := first.SoftwareUpdates().QueryUpdates(ctx, nil, true)
		return err
	})
	want := first.SoftwareUpdates().AvailableUpdates()
	if len(want) != 1 || want[0].Peer != p || want[0].Info.SoftwareVersion != 2 || want[0].CheckedAt.IsZero() || want[0].LedgerOnly {
		t.Fatalf("AvailableUpdates = %+v, want the node's update to version 2", want)
	}
	run(func(ctx context.Context) error {
		if _, err := first.SoftwareUpdates().QueryUpdates(ctx, nil, false); len(softwareupdate.ProductCheckErrors(err)) != 1 {
			t.Errorf("QueryUpdates of the ledgers = %v, want the product's check failed", err)
		}
		return nil
	})
	want = first.SoftwareUpdates().AvailableUpdates()
	if len(want) != 1 || want[0].Info.SoftwareVersion != 2 || want[0].CheckFailedAt.IsZero() || want[0].CheckError == "" {
		t.Fatalf("AvailableUpdates = %+v after the failed check, want the update kept with the failure", want)
	}
	run(first.Close)
	settings := store.New(cfg.DB)
	if _, ok, err := settings.GetSetting(t.Context(), store.Setting("controller.ota.available")); err != nil || !ok {
		t.Fatalf("the update is not in the database: ok=%v err=%v", ok, err)
	}

	again := site.ControllerConfig(fabrictest.ControllerOptions{OTA: otaCfg()})
	again.DB = cfg.DB
	var c *controller.Controller
	run(func(ctx context.Context) (err error) { c, err = controller.New(ctx, again); return err })
	got := c.SoftwareUpdates().AvailableUpdates()
	if len(got) != 1 || got[0].Peer != p || got[0].Info != want[0].Info || got[0].NodeSoftwareVersion != want[0].NodeSoftwareVersion ||
		!got[0].CheckedAt.Equal(want[0].CheckedAt) || !got[0].CheckFailedAt.Equal(want[0].CheckFailedAt) || got[0].CheckError != want[0].CheckError {
		t.Fatalf("restored %+v, want %+v", got, want)
	}
	run(c.Erase)
	if _, ok, err := settings.GetSetting(t.Context(), store.Setting("controller.ota.available")); err != nil || ok {
		t.Fatalf("the update outlived Erase: ok=%v err=%v", ok, err)
	}
}

// failingTransport fails every request, as an unreachable ledger does.
type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("ledger unreachable")
}

// TestOTAAvailableUpdateCompletedLeavesWithDone (go-fabric#733): an update
// the check found and the node then installs leaves AvailableUpdates with
// UpdateDone, and the node's new version reported afterwards (NodeChanged,
// after the manager's softwareVersion$Changed handling) withdraws nothing
// more: no UpdateWithdrawn.
func TestOTAAvailableUpdateCompletedLeavesWithDone(t *testing.T) {
	t.Parallel()
	r := newOTARig(t, nil)
	r.storeImage(t, 2)
	mgr := r.c.SoftwareUpdates()
	var mu sync.Mutex
	withdrawn := 0
	mgr.Observe(func(_ context.Context, ev controller.OTAUpdateEvent) {
		if ev.Kind == softwareupdate.UpdateWithdrawn {
			mu.Lock()
			withdrawn++
			mu.Unlock()
		}
	})
	r.run(t, func(ctx context.Context) error {
		_, err := mgr.QueryUpdates(ctx, nil, true)
		return err
	})
	if got := mgr.AvailableUpdates(); len(got) != 1 || got[0].Info.SoftwareVersion != 2 {
		t.Fatalf("AvailableUpdates = %+v, want the update to 2", got)
	}
	r.run(t, func(ctx context.Context) error {
		_, err := mgr.AddUpdateConsent(ctx, r.peer(t), softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2})
		return err
	})
	r.eventually(t, "the update done", func() bool { _, done, _ := r.snapshot(); return done > 0 })
	r.eventually(t, "the node at version 2", func() bool {
		ep := r.n.Endpoint(0)
		if ep == nil {
			return false
		}
		c := ep.Cluster(basicinformation.ClusterID)
		if c == nil || !c.Ready() {
			return false
		}
		st, _ := basicinformation.StateFrom(c)
		return st.SoftwareVersion == 2
	})
	if got := mgr.AvailableUpdates(); len(got) != 0 {
		t.Fatalf("AvailableUpdates = %+v after the update, want none", got)
	}
	r.run(t, r.c.Close) // delivers every event emitted before
	mu.Lock()
	defer mu.Unlock()
	if withdrawn != 0 {
		t.Fatalf("%d UpdateWithdrawn events, want none: the completion drops the update with UpdateDone", withdrawn)
	}
}
