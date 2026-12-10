// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package esphome_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/ble/esphome"
)

// TestNewCentralEndsWithItsContext: a proxy that accepts and never
// answers holds the first dial for ConnectTimeout; a ctx cancelled
// meanwhile ends NewCentral at once with ctx's error (review #24, the
// form of wpasupplicant.New). An ended ctx fails it before any dial.
func TestNewCentralEndsWithItsContext(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		accepted <- c // silent: never answers the hello
	}()
	t.Cleanup(func() {
		select {
		case c := <-accepted:
			_ = c.Close()
		default:
		}
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := esphome.NewCentral(ctx, []esphome.Proxy{{Addr: ln.Addr().String()}}, esphome.Options{ConnectTimeout: time.Minute})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("NewCentral with a cancelled ctx = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("NewCentral outlived its ctx")
	}

	ended, endedCancel := context.WithCancel(t.Context())
	endedCancel()
	if _, err := esphome.NewCentral(ended, []esphome.Proxy{{Addr: ln.Addr().String()}}, esphome.Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("NewCentral with an ended ctx = %v, want context.Canceled", err)
	}
}
