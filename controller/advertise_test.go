// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/mdns"
)

// TestControllerAdvertisesItsCommissionerRecord: Config.Advertise
// publishes the `_matterd._udp` record beside the operational one (matter.js
// CommissionerMdnsAdvertisement.ts:21-76 at 2fc8945be) on the controller's
// port, the vendor defaulting to the fabric's, and Close withdraws it.
func TestControllerAdvertisesItsCommissionerRecord(t *testing.T) {
	t.Parallel()
	adv := mdns.NewNoop()
	site, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) {
		cfg.Advertise = &controller.Advertise{Name: "go-fabric controller", DeviceType: 0x0016, ProductID: 0x8000}
		cfg.Advertiser = adv
	})
	active := slices.DeleteFunc(adv.Active(), func(s mdns.Service) bool { return s.ServiceType == mdns.ServiceTypeOperational })
	if len(active) != 1 {
		t.Fatalf("%d records beside the operational one, want 1", len(active))
	}
	svc := active[0]
	if svc.ServiceType != mdns.ServiceTypeCommissioner || svc.Port == 0 || len(svc.InstanceName) != 16 {
		t.Errorf("record %s/%s port %d", svc.InstanceName, svc.ServiceType, svc.Port)
	}
	vendor := c.Fabric().RootVendorID
	wantTXT := []string{"DN=go-fabric controller", "DT=22", "VP=" + strconv.Itoa(int(vendor)) + "+32768"}
	if got := svc.MarshalTXT(); !slices.Equal(got, wantTXT) {
		t.Errorf("TXT %v, want %v", got, wantTXT)
	}
	if !slices.Equal(svc.Subtypes, []string{"_V" + strconv.Itoa(int(vendor)), "_T22"}) {
		t.Errorf("subtypes %v", svc.Subtypes)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := site.Run(ctx, c.Close); err != nil {
		t.Fatal(err)
	}
	if n := len(adv.Active()); n != 0 {
		t.Errorf("%d records after Close, want 0", n)
	}
}

// TestControllerAdvertisesItsOperationalRecord: a controller that serves no
// endpoint of its own announces its node on the fabric as well, on its UDP
// port, from New until Close: a device without a session finds it there.
func TestControllerAdvertisesItsOperationalRecord(t *testing.T) {
	t.Parallel()
	adv := mdns.NewNoop()
	cfg := config(openDB(t))
	cfg.Advertiser = adv
	c, err := controller.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	active := adv.Active()
	if len(active) != 1 || active[0].ServiceType != mdns.ServiceTypeOperational || int(active[0].Port) != c.Addr().Port {
		t.Fatalf("records %+v, want the operational one on port %d", active, c.Addr().Port)
	}
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if active := adv.Active(); len(active) != 0 {
		t.Errorf("%d records after Close", len(active))
	}
}
