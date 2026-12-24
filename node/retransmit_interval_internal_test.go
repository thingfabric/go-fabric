// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestRetransmitIntervalFollowsThePeer: the session lookup the node
// attaches to its bridge answers a session's retransmission base interval
// from the intervals its peer advertised — the idle one while the peer is
// idle, the active one once it was heard within its active threshold —
// and the spec default for a peer that advertised none. The bridge's
// outbound tracker sizes every retransmission of a secure session from
// it (bridge.SessionLookup.PeerMRPSchedule); a session the lookup does not
// answer runs on the 500 ms idle default. Mirrors matter.js
// MRP.retransmissionIntervalOf, given isPeerActive
// (MessageChannel.ts:268-275), and its baseInterval (MRP.ts:181) at
// effbe2151.
func TestRetransmitIntervalFollowsThePeer(t *testing.T) {
	t.Parallel()
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSOff{}
	clk := clocktest.New(time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC))
	cfg.Clock = clk
	n := newMDNSTestNode(t, cfg)

	const idle, active, threshold = 2000 * time.Millisecond, 700 * time.Millisecond, 4000 * time.Millisecond
	stake, err := n.sec.sessions.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	advertised, err := n.sec.sessions.OpenEstablishing(stake, operational.CASESession{FabricIndex: 1, LocalNodeID: 2, PeerNodeID: 3, PeerParameters: &sessionparams.Parameters{
		SessionIdleInterval:    uint32(idle / time.Millisecond),
		SessionActiveInterval:  uint32(active / time.Millisecond),
		SessionActiveThreshold: uint16(threshold / time.Millisecond),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !n.sec.sessions.CompleteEstablishment(advertised) {
		t.Fatal("the advertised session was not established")
	}
	silent, err := openSigmaFresh(n.sec.sessions, 1, 2, 4, sigma.SessionKeys{})
	if err != nil {
		t.Fatal(err)
	}

	interval := func(id uint16) time.Duration {
		t.Helper()
		s, ok := n.sec.lookup.PeerMRPSchedule(datatype.SessionID(id))
		if !ok {
			t.Fatalf("session %d: no retransmission interval", id)
		}
		return s.BaseInterval()
	}
	// The session opens on a message heard from the peer: active.
	if got := interval(uint16(advertised.SessionID())); got != active {
		t.Errorf("an active peer's base interval is %v, want its advertised active %v", got, active)
	}
	clk.Advance(threshold + time.Second)
	if got := interval(uint16(advertised.SessionID())); got != idle {
		t.Errorf("an idle peer's base interval is %v, want its advertised idle %v", got, idle)
	}
	advertised.MarkActiveRx()
	if got := interval(uint16(advertised.SessionID())); got != active {
		t.Errorf("a peer heard again: %v, want its advertised active %v", got, active)
	}
	if got := interval(uint16(silent.SessionID())); got != mrp.SessionIdleIntervalDefault {
		t.Errorf("a peer that advertised nothing: %v, want the default %v", got, mrp.SessionIdleIntervalDefault)
	}
	if _, ok := n.sec.lookup.PeerMRPSchedule(0xfffe); ok {
		t.Error("an unknown session answered an interval")
	}
}
