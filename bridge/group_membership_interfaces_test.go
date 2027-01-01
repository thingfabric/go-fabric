// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"maps"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/internal/netwatch"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// interfaceHost is a host whose interfaces the test sets, and the socket on it:
// a group is held on the interfaces that were there when it was joined.
type interfaceHost struct {
	*Bridge

	mu     sync.Mutex
	up     map[string]string
	groups map[string][]string
}

func (h *interfaceHost) groupInterfaces() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.up
}

func (h *interfaceHost) setUp(up map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.up = up
}

func (h *interfaceHost) JoinGroup(group net.IP) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.joinLocked(group.String())
	return nil
}

func (h *interfaceHost) joinLocked(group string) {
	h.groups[group] = slices.Sorted(maps.Keys(h.up))
}

func (h *interfaceHost) LeaveGroup(group net.IP) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.groups, group.String())
	return nil
}

func (h *interfaceHost) RejoinGroups() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for group := range h.groups {
		h.joinLocked(group)
	}
}

func (h *interfaceHost) heldOn(group string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.groups[group]
}

// TestAGroupIsJoinedOnAnInterfaceThatComesLater: a group joined on the interfaces of
// the start is joined on one that comes up afterwards too, and the watch for them
// ends with the last group and with the socket.
func TestAGroupIsJoinedOnAnInterfaceThatComesLater(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", Clock: clk}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const group = "ff35:40:fd00::100:1"
	port := &settableGroupPort{addresses: []net.IP{net.ParseIP(group)}}
	b.AttachGroupMessaging(port)
	h := &interfaceHost{Bridge: b, up: map[string]string{"eth0": "a"}, groups: map[string][]string{}}
	b.groups.start(h, h)
	if got := h.heldOn(group); !slices.Equal(got, []string{"eth0"}) {
		t.Fatalf("held on %v at the start, want eth0", got)
	}
	h.setUp(map[string]string{"eth0": "a", "wlan0": "b"})
	clk.Advance(netwatch.DefaultInterval)
	if got := h.heldOn(group); !slices.Equal(got, []string{"eth0", "wlan0"}) {
		t.Fatalf("held on %v after wlan0 came up, want both", got)
	}
	b.groups.stop()
	h.groups = map[string][]string{group: nil}
	h.setUp(map[string]string{"eth0": "c"})
	clk.Advance(2 * netwatch.DefaultInterval)
	if got := h.heldOn(group); got != nil {
		t.Errorf("joined on %v after the socket was taken away", got)
	}
}
