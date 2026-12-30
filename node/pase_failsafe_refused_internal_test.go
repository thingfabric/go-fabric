// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

package node

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/failsafetest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// TestPASESessionWhoseFailSafeArmIsRefusedIsClosed, at the node's wiring:
// a PASE session whose fail-safe arm is refused — here the rollback of a
// due fail-safe the arm settled, which ends every PASE session — does not
// stay open without a fail-safe: the handshake fails and the session is
// closed (connectedhomeip
// src/app/server/CommissioningWindowManager.cpp:279-281 at 043d5633).
func TestPASESessionWhoseFailSafeArmIsRefusedIsClosed(t *testing.T) {
	t.Parallel()
	const (
		passcode   = uint32(20202021)
		iterations = 1000
	)
	salt := []byte("SPAKE2P Key Salt")
	clk := clocktest.New(time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC))
	gc, role := failsafetest.GeneralCommissioning(t, mattercore.GeneralCommissioningConfig{Version: versiontest.Profile(), Clock: clk})
	// The rollback ends every PASE session (the bridge wires its PASE
	// close here): this closer names each PASE session the manager holds,
	// the new one included, and leaves the close itself to the node.
	var sessions *operational.Manager
	if err := gc.AttachCommissioningSessions(namingSessions(func() []datatype.SessionID {
		var named []datatype.SessionID
		for _, s := range sessions.Sessions() {
			if s.IsPASE {
				named = append(named, s.SessionID)
			}
		}
		return named
	})); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := role.Control().ArmFailSafeFor(ctx, 1, 0); err != nil {
		t.Fatal(err)
	}
	clk.StepWall(2 * time.Second) // the fail-safe is due; its watcher has not run

	sessions = operational.NewManager()
	vc, err := spake2.NewVerifierContext(passcode, salt, iterations)
	if err != nil {
		t.Fatal(err)
	}
	pa, err := buildPaseAdapterFromContext(ctx, sessions, &RootClusters{GeneralCommissioning: gc, failSafe: role.Control()}, vc, salt, iterations, versiontestParameters())
	if err != nil {
		t.Fatal(err)
	}
	req := pbkdfParamRequest()
	respReply, err := pa.ProcessPBKDFParamRequest(req)
	resp := respReply.Payload
	if err != nil {
		t.Fatalf("ProcessPBKDFParamRequest: %v", err)
	}
	h := sha256.New()
	h.Write([]byte(spake2.MatterContext))
	h.Write(req)
	h.Write(resp)
	prover, err := spake2.NewProver(passcode, salt, iterations, nil, nil, h.Sum(nil))
	if err != nil {
		t.Fatal(err)
	}
	pA, err := prover.GeneratePake1()
	if err != nil {
		t.Fatal(err)
	}
	pake2Reply, err := pa.ProcessPake1(spake2.EncodePake1(pA))
	pake2 := pake2Reply.Payload
	if err != nil {
		t.Fatalf("ProcessPake1: %v", err)
	}
	pB, cB, err := spake2.DecodePake2(pake2)
	if err != nil {
		t.Fatal(err)
	}
	cA, err := prover.ProcessPake2(pB, cB)
	if err != nil {
		t.Fatal(err)
	}
	_, pake3Err := pa.ProcessPake3(spake2.EncodePake3(cA))

	for _, s := range sessions.Sessions() {
		if s.IsPASE {
			t.Fatalf("PASE session %d is open, its fail-safe arm refused (fail-safe armed: %v; Pake3: %v)", s.SessionID, gc.FailSafeArmed(), pake3Err)
		}
	}
	if pake3Err == nil {
		t.Error("Pake3 succeeded for a session the node closed")
	}
}

// namingSessions is a CommissioningSessions port whose fail-safe closer
// names the sessions fn returns and closes none itself.
type namingSessions func() []datatype.SessionID

func (f namingSessions) CloseFailSafeSessions(context.Context) []datatype.SessionID { return f() }
func (namingSessions) TrackFailSafeAttempt(context.Context, bool)                   {}
func (namingSessions) EndCommissioning()                                            {}
func (namingSessions) CommissioningWindowOpen() bool                                { return false }
func (namingSessions) CloseCommissioningSessions()                                  {}
