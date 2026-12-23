// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

// The case matter.js #4794 added to
// packages/node/test/node/ClientConnectivityTest.ts (:333-409 at effbe2151),
// ported by meaning onto the connection process: what a peer is sent that
// acknowledges no Sigma1 for 20 minutes. First one message, as often as MRP
// sends any at least; then new ones, each on an exchange of its own and three
// times, with the pauses of the backoff as long as they had become. matter.js
// drops the messages on the way to a running device and lets one through at
// the end; here the socket answers nothing. The schedule is
// initial_contact.go's.

import (
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/transport/mrp"
)

func TestConnectionRefreshesUnacknowledgedSigma1Parity(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr9)})
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		start := h.clock.Now()
		type sigma1 struct {
			first time.Duration
			at    []time.Duration
		}
		byExchange := map[uint16]*sigma1{}
		var order []uint16
		drain := func() {
			for {
				select {
				case d := <-h.udp.ch:
					if d.to.String() != addr9 {
						continue
					}
					u := decodeUnsecured(t, d.bytes)
					if mrp.SCOpcode(u.proto.Opcode) != mrp.SCOpcodeSigma1 {
						continue
					}
					elapsed := h.clock.Now().Sub(start)
					s, ok := byExchange[uint16(u.proto.ExchangeID)]
					if !ok {
						s = &sigma1{first: elapsed}
						byExchange[uint16(u.proto.ExchangeID)] = s
						order = append(order, uint16(u.proto.ExchangeID))
					}
					s.at = append(s.at, elapsed)
				default:
					return
				}
			}
		}
		const lossWindow = 20 * time.Minute
		for h.clock.Now().Sub(start) < lossWindow {
			synctest.Wait()
			drain()
			h.clock.Advance(time.Second)
		}
		synctest.Wait()
		drain()

		timing := DefaultTiming()
		if len(order) < 2 {
			t.Fatalf("%d Sigma1 messages in %v, want a fresh one after the first", len(order), lossWindow)
		}
		if first := byExchange[order[0]]; len(first.at) < exchange.MaxTransmissions {
			t.Fatalf("the first Sigma1 went out %d times, want at least the MRP budget %d", len(first.at), exchange.MaxTransmissions)
		}
		// Of the later messages only those count that had time for all their
		// transmissions before the window closed.
		refreshCycle := 4 * timing.MaxDelayBetweenInitialContactRetries
		refreshed := 0
		for _, id := range order[1:] {
			s := byExchange[id]
			if s.first >= lossWindow-refreshCycle {
				continue
			}
			refreshed++
			if len(s.at) != transmissionsPerRefresh {
				t.Fatalf("a fresh Sigma1 went out %d times, want %d", len(s.at), transmissionsPerRefresh)
			}
			if gap := s.at[1] - s.at[0]; gap <= 2*time.Second {
				t.Fatalf("a fresh Sigma1's first retransmission after %v, want the continued backoff", gap)
			}
		}
		t.Logf("%d Sigma1 messages, the first sent %d times, %d fresh ones inside the window", len(order), len(byExchange[order[0]].at), refreshed)
		if refreshed == 0 {
			t.Fatal("no fresh Sigma1 inside the window")
		}
		p.Close(closingCtx())
	})
}
