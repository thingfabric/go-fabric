// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build linux

package bluez

import (
	"context"
	"sync"
	"testing"

	"github.com/godbus/dbus/v5"
)

// TestCloseWaitsForTheC2Delivery: Close returns only once the C2
// subscriber in flight returned (review #16, ADR 0026 principle 5). The
// signal loop has ended before Close waits for the deliveries, so a Close
// still out once the loop is gone is one waiting for the subscriber.
func TestCloseWaitsForTheC2Delivery(t *testing.T) {
	b, d, c, conn, err := connectTo(t, 247, false)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	if err := conn.SubscribeC2(context.Background(), func([]byte) {
		once.Do(func() { close(entered) })
		<-release
	}); err != nil {
		t.Fatal(err)
	}
	b.setProps(d.char(0x0d), ifaceGattChar, map[string]dbus.Variant{"Value": dbus.MakeVariant([]byte{1})})
	<-entered
	done := make(chan error, 1)
	go func() { done <- c.Close() }()
	<-c.dispatched
	select {
	case <-done:
		t.Fatal("Close returned while the C2 subscriber still ran")
	default:
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
