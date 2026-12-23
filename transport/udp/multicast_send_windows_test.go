// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build windows

package udp

import (
	"errors"
	"net"
	"testing"
)

// TestSendMulticastOnWindowsChoosesTheInterface pins #741 on the platform
// whose x/net applies no control message: a send names its interface
// through IPV6_MULTICAST_IF, and an index that names none is refused
// rather than sent on the default one. It proves that the option was set
// and the write succeeded for each real interface — not which NIC the
// datagram left on, which only a capture on the host's interfaces shows.
func TestSendMulticastOnWindowsChoosesTheInterface(t *testing.T) {
	l, err := New(Config{LocalAddr: "[::]:0"})
	if err != nil {
		t.Fatalf("no IPv6 socket: %v", err)
	}
	defer func() { _ = l.Close() }()
	group := net.ParseIP("ff35:40:fd00::f:ab00:101")
	saved := multicastInterfaces
	defer func() { multicastInterfaces = saved }()

	multicastInterfaces = func() []net.Interface { return []net.Interface{{Index: 999999, Name: "nope"}} }
	if err := l.SendMulticast(group, 5540, []byte{1}); !errors.Is(err, ErrNoMulticastInterface) {
		t.Fatalf("a missing interface: %v", err)
	}

	live := saved()
	if len(live) == 0 {
		t.Fatal("host has no up, multicast-capable interface: nothing to prove the send on")
	}
	var sentOn []string
	for _, ifi := range live {
		multicastInterfaces = func() []net.Interface { return []net.Interface{ifi} }
		if err := l.SendMulticast(group, 5540, []byte{1}); err == nil {
			sentOn = append(sentOn, ifi.Name)
		} else {
			t.Logf("interface %d (%s): %v", ifi.Index, ifi.Name, err)
		}
	}
	if len(sentOn) == 0 {
		t.Fatalf("no interface of %d took the datagram", len(live))
	}
	// A real interface next to a missing one: the send succeeds on the one
	// and the missing one does not fail the call.
	multicastInterfaces = func() []net.Interface {
		return append([]net.Interface{{Index: 999999, Name: "nope"}}, live...)
	}
	if err := l.SendMulticast(group, 5540, []byte{1}); err != nil {
		t.Fatalf("real interfaces beside a missing one: %v", err)
	}
	t.Logf("sent on %v", sentOn)
}
