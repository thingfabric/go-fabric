// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
)

// lateCentral is a BLE central that hands the search its peripheral only
// once hold has passed: the scanner asks whether the peripheral is
// reachable, first when it hears it, then when it offers it to the search,
// and the second answer waits.
type lateCentral struct {
	*bletest.Central
	clk   clock.Clock
	hold  time.Duration
	asked atomic.Int32
}

func (l *lateCentral) IsPeripheralReachable(string) bool {
	if l.asked.Add(1) == 2 {
		<-clock.After(l.clk, l.hold)
	}
	return true
}

// TestPairDeviceFoundAsTheSearchEnds: a device that is found and whose
// attempt has not started when the search ends did answer, so the error is
// the search's own and not ErrNoDevice — as in matter.js, whose
// attemptCount holds the attempts registered and not those started
// (packages/node/src/behavior/system/controller/discovery/ParallelPaseDiscovery.ts:224-235
// at 2fc8945be). A device whose advertisement names another product than the
// code is passed over, registers none, and leaves ErrNoDevice.
func TestPairDeviceFoundAsTheSearchEnds(t *testing.T) {
	t.Parallel()
	gaveUp := errors.New("the user gave up")
	for name, tc := range map[string]struct {
		product  uint16
		cancel   bool
		want     error
		noDevice bool
	}{
		"at the timeout":              {product: 0x8001, want: discovery.ErrDiscoveryIncomplete},
		"at a cancel":                 {product: 0x8001, cancel: true, want: gaveUp},
		"passed over, at the timeout": {product: 0x8002, want: discovery.ErrDeviceNotDiscovered, noDevice: true},
		"passed over, at a cancel":    {product: 0x8002, cancel: true, want: gaveUp, noDevice: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site, dev, c := siteController(t, fabrictest.Topology{BLE: true, Configure: func(cfg *node.Config) {
				cfg.Network.WiFi = &node.WiFi{Driver: &wifiDriver{}}
			}}, nil)
			code, err := setup.ManualCodeLong(dev.Discriminator(), dev.Passcode(), 0xFFF1, tc.product)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			if tc.cancel {
				site.Clock().AfterFunc(searchBound/2, func() { cancel(gaveUp) })
			}
			l := &progressLog{}
			opts := controller.WithoutIPSearch(controller.PairOptions{
				BLE:           &lateCentral{Central: bletest.NewCentral(dev.BLE()), clk: site.Clock(), hold: searchBound + time.Second},
				WiFi:          &commissioner.WiFiNetwork{SSID: "lab", Credentials: "secret12"},
				SearchTimeout: searchBound, OnAttestationFailure: acceptTestAttestation, Progress: l.add,
			})
			runCtx, stop := context.WithTimeout(context.Background(), time.Minute)
			defer stop()
			var perr error
			if err := site.Run(runCtx, func(context.Context) error {
				_, perr = c.Pair(ctx, controller.ByCode(code), opts)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(perr, tc.want) || errors.Is(perr, controller.ErrNoDevice) != tc.noDevice {
				t.Fatalf("Pair: %v, want %v, ErrNoDevice %v", perr, tc.want, tc.noDevice)
			}
			if got := l.lines(); !slices.Contains(got, "2.1 Discovery failed") || slices.Contains(got, "2.2 PASE started") {
				t.Fatalf("progress %q, want the search failed and no attempt", got)
			}
		})
	}
}
