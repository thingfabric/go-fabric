// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// TestDefaultOTAManagerJudgesBySessionActivity (issue 682, owner decision
// "Port am Manager"): with no Manager configured, the node builds the
// default manager with its own session activity — the peer's last
// activity on a session of the node's session manager, and no answer for
// a session it does not hold — so the manager can tell a requestor's
// reboot from a query beside a live transfer (review II, F-db021da0-27).
func TestDefaultOTAManagerJudgesBySessionActivity(t *testing.T) {
	t.Parallel()
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSOff{}
	clk := clocktest.New(time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC))
	cfg.Clock = clk
	cfg.OTAProvider = &OTAProviderConfig{ImageSource: anImage{}, BDXMaxBlockSize: 512}
	n := newMDNSTestNode(t, cfg)

	mcfg := n.defaultOTAManagerConfig(cfg.OTAProvider)
	if mcfg.SessionActivity == nil {
		t.Fatal("the default manager has no session activity")
	}
	if mcfg.BDX != n.bdx || mcfg.BDXMaxBlockSize != 512 || mcfg.Clock != n.cfg.Clock {
		t.Errorf("the default manager's BDX %p, block size %d, clock %v; want the node's %p, 512, %v",
			mcfg.BDX, mcfg.BDXMaxBlockSize, mcfg.Clock, n.bdx, n.cfg.Clock)
	}

	e, err := openSigmaFresh(n.sec.sessions, 1, 2, 3, sigma.SessionKeys{})
	if err != nil {
		t.Fatal(err)
	}
	opened := clk.Now()
	if at, ok := mcfg.SessionActivity(e.SessionID()); !ok || !at.Equal(opened) {
		t.Errorf("activity of a fresh session: %v, %v; want %v, true", at, ok, opened)
	}
	clk.Advance(5 * time.Second)
	e.MarkActiveRx()
	if at, ok := mcfg.SessionActivity(e.SessionID()); !ok || !at.Equal(clk.Now()) {
		t.Errorf("activity after the peer sent: %v, %v; want %v, true", at, ok, clk.Now())
	}
	if _, ok := mcfg.SessionActivity(e.SessionID() + 1); ok {
		t.Error("a session the node does not hold has activity")
	}
}
