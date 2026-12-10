// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/fabrictest"
)

// TestSoftwareUpdatesAfterCloseFail (decision A9): a host that kept the
// SoftwareUpdates of a controller — an Observe callback delivering an
// event Close left queued does — and changes a consent or starts a check
// after Close gets the controller's closed error, not a success the
// closed manager no longer keeps, and nothing is stored.
func TestSoftwareUpdatesAfterCloseFail(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{OTA: &controller.OTAConfig{
		Images: softwareupdate.NewImages(softwareupdate.ImagesConfig{}),
	}})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var c *controller.Controller
	if err := site.Run(ctx, func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err }); err != nil {
		t.Fatal(err)
	}
	su := c.SoftwareUpdates()
	if su == nil {
		t.Fatal("no SoftwareUpdates with OTA configured: the test shows nothing")
	}
	if err := site.Run(ctx, c.Close); err != nil {
		t.Fatal(err)
	}
	p := exchange.PeerAddress{FabricIndex: 1, NodeID: 2}
	tgt := softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2}
	closedErr := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, controller.ErrConfiguration) {
			t.Errorf("%s after Close: %v, want the closed error (ErrConfiguration)", name, err)
		}
	}
	queued, err := su.AddUpdateConsent(ctx, p, tgt)
	closedErr("AddUpdateConsent", err)
	if queued {
		t.Error("AddUpdateConsent after Close reports a queued update")
	}
	closedErr("ForceUpdate", su.ForceUpdate(ctx, p, tgt))
	closedErr("RemoveConsent", su.RemoveConsent(p, 0))
	_, err = su.QueryUpdates(ctx, nil, true)
	closedErr("QueryUpdates", err)
	closedErr("CheckForUpdates", su.CheckForUpdates(ctx))
	if su.HasConsent(p, 0) {
		t.Error("a consent was stored after Close")
	}
}
