// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"net"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/internal/portbind"
)

// TestStartAfterThePortIsFree: a Start that finds its port taken fails and leaves the
// node startable: once the other socket is closed, a second Start serves on the port.
func TestStartAfterThePortIsFree(t *testing.T) {
	t.Parallel()
	taken, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	addr := taken.LocalAddr().String()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.Network.Listen = addr
	n := newNode(t, cfg)
	if err := n.Start(t.Context()); !portbind.Taken(err) {
		t.Fatalf("Start on a taken port: %v", err)
	}
	if err := taken.Close(); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(t.Context()); err != nil {
		t.Fatalf("Start once the port is free: %v", err)
	}
	if got := n.Bridge().LocalAddr(); got != addr {
		t.Fatalf("served at %s, want %s", got, addr)
	}
}
