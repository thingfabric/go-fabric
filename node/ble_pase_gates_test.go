// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/ble"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
)

// paseOverBLE runs a commissioning over a BLE link of its own up to PASE,
// with the device's passcode plus off, and reports whether PASE succeeded.
func paseOverBLE(t *testing.T, site *fabrictest.Site, dev *fabrictest.Device, c *fabrictest.Controller, off uint32) bool {
	t.Helper()
	var ch *ble.Channel
	if err := site.Run(bleCtx(t), func(ctx context.Context) (err error) {
		ch, err = ble.Dial(ctx, bletest.NewCentral(dev.BLE()), ble.Peripheral{Address: dev.BLE().Address}, ble.DialOptions{Version: versiontest.Profile()})
		return err
	}); err != nil {
		t.Fatalf("Dial: %v", err)
	}
	ctx, cancel := context.WithCancel(bleCtx(t))
	defer cancel()
	var established atomic.Bool
	_, err := c.Commission(ctx, dev, fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) {
		o.Addresses, o.Channel = nil, ch
		o.Passcode += off
		o.Progress = func(_ context.Context, s commissioner.Step) {
			if s.Name == commissioner.StepPASE && s.Phase == commissioner.StepSucceeded {
				established.Store(true)
				cancel()
			}
		}
	}})
	if err == nil {
		t.Fatal("the commissioning went past PASE")
	}
	return established.Load()
}

// TestPASEOverBLEPassesTheGates: a PASE pairing over a BLE link meets the
// gates one over UDP does. It is refused while no window is open, while a
// PASE session exists, and during the lockout twenty wrong passcodes over
// BLE engage; in an open window it succeeds.
func TestPASEOverBLEPassesTheGates(t *testing.T) {
	setWindow := func(t *testing.T, dev *fabrictest.Device, open bool) {
		t.Helper()
		if err := dev.Act(func(n *node.Node) error {
			if open {
				return n.OpenOwnWindow(t.Context(), 0)
			}
			return n.CloseWindow(t.Context())
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("window closed", func(t *testing.T) {
		site, dev, c := bleSite(t, joinWiFi{})
		radioState(t, site, dev.BLE().Radio(), true, "the uncommissioned node on BLE")
		setWindow(t, dev, false)
		if paseOverBLE(t, site, dev, c, 0) {
			t.Fatal("PASE established with the window closed")
		}
		setWindow(t, dev, true)
		if !paseOverBLE(t, site, dev, c, 0) {
			t.Error("no PASE in the open window")
		}
	})
	t.Run("PASE session exists", func(t *testing.T) {
		site, dev, c := bleSite(t, joinWiFi{})
		radioState(t, site, dev.BLE().Radio(), true, "the uncommissioned node on BLE")
		if _, err := c.PASE(bleCtx(t), dev); err != nil {
			t.Fatal(err)
		}
		if paseOverBLE(t, site, dev, c, 0) {
			t.Error("a second PASE session was established over BLE")
		}
	})
	t.Run("lockout", func(t *testing.T) {
		site, dev, c := bleSite(t, joinWiFi{})
		radioState(t, site, dev.BLE().Radio(), true, "the uncommissioned node on BLE")
		// The link may drop before the commissioner's failure report is out:
		// that pairing ends, and counts, when its minute has run out and the
		// next one begins. So twenty wrong passcodes take 21 pairings at
		// most.
		wrong := 0
		for ; dev.Node().Window().Open; wrong++ {
			if wrong == 21 {
				t.Fatal("the window is open after 21 wrong passcodes")
			}
			if paseOverBLE(t, site, dev, c, 1) {
				t.Fatal("PASE established with a wrong passcode")
			}
			if err := site.Step(bleCtx(t), time.Minute+time.Second); err != nil {
				t.Fatal(err)
			}
		}
		if wrong < 20 {
			t.Fatalf("the window closed after %d wrong passcodes, want 20", wrong)
		}
		if paseOverBLE(t, site, dev, c, 0) {
			t.Error("PASE established during the lockout")
		}
		setWindow(t, dev, true)
		if !paseOverBLE(t, site, dev, c, 0) {
			t.Error("no PASE in the window opened after the lockout")
		}
	})
}
