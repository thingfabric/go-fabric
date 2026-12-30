// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package exchange

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/route"
)

// bleConn is a Conn that names BLE as its transport, as the BTP channel
// does.
type bleConn struct{ *mxConn }

func (bleConn) Transport() route.Transport { return route.TransportBLE }

// unixChannel is a TCP channel whose remote address is no IP address.
type unixChannel struct{ *fakeChannel }

func (unixChannel) Remote() net.Addr { return &net.UnixAddr{Name: "/run/matter", Net: "unix"} }

// TestBindRefusesARouteOfAnotherTransport: a manager whose Conn names its
// transport refuses a session on a UDP or BLE route of another — a UDP
// route on the BTP channel would run MRP over BTP — and binds one of its
// own.
func TestBindRefusesARouteOfAnotherTransport(t *testing.T) {
	t.Parallel()
	m, err := NewManager(bleConn{&mxConn{sent: make(chan struct{}, 64)}}, Config{Version: versiontest.Profile(), Clock: newFakeClock()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	udp := route.UDP(netip.MustParseAddrPort("[fd00::1]:5540"))
	if _, err := m.NewUnsecuredSession(udp, nil); !errors.Is(err, ErrUnboundRoute) {
		t.Fatalf("a UDP route on a BLE connection: %v, want ErrUnboundRoute", err)
	}
	if _, err := m.NewUnsecuredSession(route.BLE("peripheral"), nil); err != nil {
		t.Fatalf("a BLE route on a BLE connection: %v", err)
	}
}

// TestAttachChannelRefusesARemoteWithoutAnIPAddress: a channel whose
// remote address is no IP address and port could be named by no route; it
// is refused instead of attached to a route bind refuses.
func TestAttachChannelRefusesARemoteWithoutAnIPAddress(t *testing.T) {
	t.Parallel()
	m := bindingManager(t)
	ch := unixChannel{newFakeChannel(5540)}
	if _, err := m.AttachChannel(ch); !errors.Is(err, ErrUnboundRoute) {
		t.Fatalf("AttachChannel: %v, want ErrUnboundRoute", err)
	}
}

// TestASessionIsNotRegisteredOnAChannelThatClosedAfterTheBind: a channel
// that closes between bind and the registration has had its sessions
// evicted already; the registration refuses the session with
// ErrTransportClosed instead of binding it to the dead channel.
func TestASessionIsNotRegisteredOnAChannelThatClosedAfterTheBind(t *testing.T) {
	t.Parallel()
	m := bindingManager(t)
	ch := newFakeChannel(5540)
	r := attach(t, m, ch)
	bound, err := m.bind(r)
	if err != nil || bound != ch {
		t.Fatalf("bind: %v, %v", bound, err)
	}
	_ = ch.Close(context.Background())
	for {
		m.mu.Lock()
		_, held := m.channels[r]
		m.mu.Unlock()
		if !held {
			break
		}
	}
	m.mu.Lock()
	err = m.stillBound(r, bound)
	m.mu.Unlock()
	if !errors.Is(err, ErrTransportClosed) {
		t.Fatalf("stillBound after the close: %v, want ErrTransportClosed", err)
	}
	if _, err := m.NewUnsecuredSession(r, nil); !errors.Is(err, ErrUnboundRoute) {
		t.Fatalf("a session on the closed channel's route: %v, want ErrUnboundRoute", err)
	}
}
