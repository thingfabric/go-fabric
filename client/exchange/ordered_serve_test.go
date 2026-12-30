// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

package exchange

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

// TestOrderedServeKeepsASessionsDatagramsInOrder: the manager on a UDP
// socket served in order per secure session (transport/udp ServeOrdered
// keyed by message.SessionOrderKey, as controller.New serves its socket)
// takes a session's messages in the order they arrived, so a later message
// never overtakes an earlier one on the receive path — matter.js handles
// each datagram's non-I/O continuation before the next (ExchangeManager.ts:670
// at 2fc8945be, a runtime property), chip on its one thread
// (ExchangeMgr.cpp:295-302 at 043d5633). Without the order the listener
// gives every datagram a goroutine of its own and a burst arrives shuffled.
func TestOrderedServeKeepsASessionsDatagramsInOrder(t *testing.T) {
	t.Parallel()
	m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
	s, p := newSecurePair(t, m, 0x0314, false)
	l, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = l.ServeOrdered(ctx, message.SessionOrderKey, func(buf []byte, src *net.UDPAddr, _ func()) { m.HandleMessage(buf, route.FromUDPAddr(src)) })
	}()
	t.Cleanup(func() { cancel(); <-served; _ = l.Close() })

	// The burst is spread over enough exchanges that none holds more
	// than maxQueuedMessages unread; the order is checked over the
	// session's whole burst.
	const burst = 200
	const spread = burst/maxQueuedMessages + 1
	var mu sync.Mutex
	var counters []uint32
	all := make(chan struct{})
	onReceive := func(msg *Message, _ bool) {
		mu.Lock()
		defer mu.Unlock()
		counters = append(counters, uint32(msg.Counter))
		if len(counters) == burst {
			close(all)
		}
	}
	xs := make([]*Exchange, spread)
	for i := range xs {
		if xs[i], err = m.Initiate(s, im.InteractionModelProtocolID, Options{OnReceive: onReceive}); err != nil {
			t.Fatal(err)
		}
	}
	peer, err := net.DialUDP("udp4", nil, l.LocalAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	for i := range burst {
		hdr := message.Header{SessionID: s.ID()}
		proto := message.ProtocolHeader{Opcode: im.OpcodeReportData, ExchangeID: xs[i%spread].ID(), ProtocolID: im.InteractionModelProtocolID}
		sealed, err := p.ch.Encrypt(&hdr, append(headerBytes(proto), 0x15, 0x18))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := peer.Write(append(headerBytes(hdr), sealed...)); err != nil {
			t.Fatal(err)
		}
	}
	wait, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	select {
	case <-all:
	case <-wait.Done():
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("%d of %d messages taken", len(counters), burst)
	}
	mu.Lock()
	defer mu.Unlock()
	for i := 1; i < len(counters); i++ {
		if counters[i] <= counters[i-1] {
			t.Fatalf("message %d (counter %d) taken after counter %d: out of arrival order", i, counters[i], counters[i-1])
		}
	}
}
