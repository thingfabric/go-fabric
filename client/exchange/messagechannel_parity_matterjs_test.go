// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

// A port of "MessageChannel socket swap", matter.js
// packages/protocol/test/protocol/MessageChannelTest.ts:23-61 at 2fc8945be.
// The Go MessageChannel is folded into the Session: Session.SetRoute is the
// swap and Session.OnRouteChanged the networkAddressChanged observable. The
// cases here hold the route the session reports and sends to, not the
// observer, which address_test.go holds. The two cases of "MessageChannel
// release" (MessageChannelTest.ts:63-94) are not ported; the TCP cases are
// in messagechannel_tcp_parity_matterjs_test.go.

import (
	"context"
	"net"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/route"
)

func TestMessageChannelSocketSwap(t *testing.T) {
	t.Parallel()
	one := route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("::1"), Port: 5540})
	t.Run("emits networkAddressChanged when the socket swaps to a different address", func(t *testing.T) {
		t.Parallel()
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, err := m.NewUnsecuredSession(one, nil)
		if err != nil {
			t.Fatal(err)
		}
		s.SetRoute(route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("::2"), Port: 5540}))
		if got := s.Route().AddrPort().Addr().String(); got != "::2" {
			t.Fatalf("address = %s, want ::2", got)
		}
		x, _ := m.Initiate(s, 0, Options{})
		if err := x.Send(context.Background(), 0x20, nil, SendOptions{SuppressAck: true, DisableMRP: true}); err != nil {
			t.Fatal(err)
		}
		if got := conn.next(t).to.AddrPort().Addr().String(); got != "::2" {
			t.Errorf("sent to %s, want ::2", got)
		}
	})
	t.Run("does not emit when the socket swaps to the same address", func(t *testing.T) {
		t.Parallel()
		m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, err := m.NewUnsecuredSession(one, nil)
		if err != nil {
			t.Fatal(err)
		}
		s.SetRoute(route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("::1"), Port: 5540}))
		if got := s.Route().AddrPort().Addr().String(); got != "::1" {
			t.Errorf("address = %s, want ::1", got)
		}
	})
}
