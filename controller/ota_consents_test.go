// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/store"
)

// TestOTAConsentSurvivesAControllerRestart (#705): the consent a host gave
// is kept in the controller's database, restored by the controller that
// comes back on it, and erased with it.
func TestOTAConsentSurvivesAControllerRestart(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	dev := site.AddDevice(fabrictest.Topology{})
	otaCfg := func() *controller.OTAConfig {
		return &controller.OTAConfig{Images: softwareupdate.NewImages(softwareupdate.ImagesConfig{})}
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
	var p exchange.PeerAddress
	run(func(ctx context.Context) error {
		n, err := first.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		if err != nil {
			return err
		}
		var ok bool
		if p, ok = n.PeerAddress(); !ok {
			t.Fatal("the paired node has no address")
		}
		_, err = first.SoftwareUpdates().AddUpdateConsent(ctx, p, softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2})
		return err
	})
	if !first.SoftwareUpdates().HasConsent(p, 2) {
		t.Fatal("no consent before the restart: the test shows nothing")
	}
	run(first.Close)
	settings := store.New(cfg.DB)
	if _, ok, err := settings.GetSetting(t.Context(), store.Setting("controller.ota.consents")); err != nil || !ok {
		t.Fatalf("the consent is not in the database: ok=%v err=%v", ok, err)
	}

	again := site.ControllerConfig(fabrictest.ControllerOptions{OTA: otaCfg()})
	again.DB = cfg.DB
	var c *controller.Controller
	run(func(ctx context.Context) (err error) { c, err = controller.New(ctx, again); return err })
	if !c.SoftwareUpdates().HasConsent(p, 2) {
		t.Fatal("the restarted controller holds no consent to version 2")
	}
	run(c.Erase)
	if _, ok, err := settings.GetSetting(t.Context(), store.Setting("controller.ota.consents")); err != nil || ok {
		t.Fatalf("the consent outlived Erase: ok=%v err=%v", ok, err)
	}
}
