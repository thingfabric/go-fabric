// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udp_test

import (
	"net"
	"testing"

	"thingfabric.dev/go-fabric/transport/udp"
)

// userspaceSocket is a socket the kernel does not know: a [udp.PacketConn]
// and nothing more.
type userspaceSocket struct{ udp.PacketConn }

// TestListenerKernelSocket: a socket New bound and one the caller bound are
// the kernel's, a userspace one is not.
func TestListenerKernelSocket(t *testing.T) {
	t.Parallel()
	own, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = own.Close() }()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	bound := udp.NewFromConn(conn)
	defer func() { _ = bound.Close() }()
	if !own.KernelSocket() || !bound.KernelSocket() {
		t.Errorf("New: %v, a bound *net.UDPConn: %v, want the kernel's for both", own.KernelSocket(), bound.KernelSocket())
	}
	if udp.NewFromConn(userspaceSocket{conn}).KernelSocket() {
		t.Error("a userspace socket reads as the kernel's")
	}
}
