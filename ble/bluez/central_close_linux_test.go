// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build linux

package bluez

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// TestCloseWaitsForTheC2Delivery: Close returns only once the C2
// subscriber in flight returned, and no value reaches it afterwards
// (review #16, ADR 0026 principle 5).
func TestCloseWaitsForTheC2Delivery(t *testing.T) {
	b, d, c, conn, err := connectTo(t, 247, false)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var closed atomic.Bool
	var late atomic.Int32
	var once sync.Once
	if err := conn.SubscribeC2(context.Background(), func([]byte) {
		if closed.Load() {
			late.Add(1)
		}
		once.Do(func() { close(entered) })
		<-release
	}); err != nil {
		t.Fatal(err)
	}
	notify := func(v byte) {
		b.setProps(d.char(0x0d), ifaceGattChar, map[string]dbus.Variant{"Value": dbus.MakeVariant([]byte{v})})
	}
	notify(1)
	<-entered
	notify(2) // queued behind the value in hand
	done := make(chan error, 1)
	go func() { done <- c.Close() }()
	select {
	case <-done:
		t.Fatal("Close returned while the C2 subscriber still ran")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return once the subscriber did")
	}
	closed.Store(true)
	notify(3)
	time.Sleep(20 * time.Millisecond)
	if n := late.Load(); n != 0 {
		t.Fatalf("%d C2 values delivered after Close", n)
	}
}
