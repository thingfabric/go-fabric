// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build linux

package bluez

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/godbus/dbus/v5"
)

// TestCloseWaitsForTheC2Delivery: Close returns only once the C2
// subscriber in flight returned (review #16, ADR 0026 principle 5). In a
// synctest bubble the second Wait leaves Close either returned — without
// the central's work count, which the subscriber's flag then shows unset —
// or durably blocked on that count, released only by the subscriber.
func TestCloseWaitsForTheC2Delivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, d, c, conn, err := connectTo(t, 247, false)
		if err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		var returned atomic.Bool
		if err := conn.SubscribeC2(context.Background(), func([]byte) {
			<-release
			returned.Store(true)
		}); err != nil {
			t.Fatal(err)
		}
		b.setProps(d.char(0x0d), ifaceGattChar, map[string]dbus.Variant{"Value": dbus.MakeVariant([]byte{1})})
		synctest.Wait() // the subscriber holds the value, blocked on release
		closed := make(chan bool, 1)
		go func() {
			if err := c.Close(); err != nil {
				t.Error(err)
			}
			closed <- returned.Load()
		}()
		synctest.Wait() // Close returned, or waits for the subscriber
		close(release)
		if !<-closed {
			t.Fatal("Close returned while the C2 subscriber still ran")
		}
	})
}
