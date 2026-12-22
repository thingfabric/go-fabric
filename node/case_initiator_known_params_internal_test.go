// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"crypto/rand"
	"log/slog"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
)

// TestCaseInitiatorProviderHandsTheRecordsParameters: the provider hands
// the bridge the peer's resumption record's parameters as what the node
// last knew of the peer (bridge.CaseInitiation.KnownPeerParameters), and
// the session it registers falls back to the known parameters the bridge
// hands back for an interval the peer's answer left out.
func TestCaseInitiatorProviderHandsTheRecordsParameters(t *testing.T) {
	t.Parallel()
	fx := newCaseFabricFixture(t)
	st := fabricStore(t, fx)
	sessions := operational.NewManager(st)
	fx.ids.resumptions = st
	ctx := context.Background()
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	if err := sessions.PersistResumption(ctx, store.ResumptionRecord{
		FabricIndex: 1, PeerNodeID: fx.peer.NodeID, ResumptionID: id, SharedSecret: make([]byte, 32),
		SessionParameters: sessionparams.Parameters{SessionIdleInterval: 7000},
	}); err != nil {
		t.Fatal(err)
	}
	provider := caseInitiatorProvider(st, sessions, fx.ids, slog.New(slog.DiscardHandler), nil)
	init, err := provider(ctx, 1, fx.peer.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if init.KnownPeerParameters == nil || init.KnownPeerParameters.SessionIdleInterval != 7000 {
		t.Fatalf("KnownPeerParameters %+v, want the record's (idle 7000)", init.KnownPeerParameters)
	}
	var keys sigma.SessionKeys
	_, _ = rand.Read(keys.I2RKey[:])
	_, _ = rand.Read(keys.R2IKey[:])
	known := &sessionparams.Parameters{SessionIdleInterval: 7000, SessionActiveInterval: 1000}
	if err := init.OnEstablished(ctx, sigma.InitiatorResult{PeerNodeID: fx.peer.NodeID, PeerSessionID: 0x2002, Keys: keys}, known); err != nil {
		t.Fatal(err)
	}
	ids := sessions.SessionIDsForPeer(1, fx.peer.NodeID)
	if len(ids) != 1 {
		t.Fatalf("sessions for the peer: %v, want one", ids)
	}
	e, err := sessions.Get(ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if idle, active, _, _ := e.PeerMRPSchedule(); idle != 7*time.Second || active != time.Second {
		t.Errorf("session schedule idle %v active %v, want the known 7s / 1s", idle, active)
	}
}
