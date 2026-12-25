// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// fabricClosingRegistry is a session registry that records its
// fabric-wide closes.
type fabricClosingRegistry struct {
	fakeSessionRegistry
	mu     sync.Mutex
	closed []uint8
	// excepted records each CloseFabricExcept as {fabric, kept session}.
	excepted [][2]uint16
}

func (r *fabricClosingRegistry) CloseFabricExcept(fabricIndex datatype.FabricIndex, exceptSessionID datatype.SessionID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.excepted = append(r.excepted, [2]uint16{uint16(fabricIndex), uint16(exceptSessionID)})
}

func (r *fabricClosingRegistry) exceptCloses() [][2]uint16 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][2]uint16(nil), r.excepted...)
}

func (r *fabricClosingRegistry) CloseFabric(fabricIndex datatype.FabricIndex) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = append(r.closed, uint8(fabricIndex))
}

func (r *fabricClosingRegistry) closedFabrics() []uint8 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]uint8(nil), r.closed...)
}

// TestEmitFabricRemovedClosesTheFabricsSessions: a removed fabric's
// sessions end, as in matter.js, whose Fabric.delete closes them
// (#closeSessions, Fabric.ts:487-497 at effbe2151) — inside the
// RemoveFabric command only once its response is out, outside a command at
// once (TC-CADMIN-1.15 step 12).
func TestEmitFabricRemovedClosesTheFabricsSessions(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	reg := &fabricClosingRegistry{}
	b.AttachSessionRegistry(reg)

	after := &im.AfterResponse{}
	b.EmitFabricRemoved(im.WithAfterResponse(context.Background(), after), 2)
	if got := reg.closedFabrics(); len(got) != 0 {
		t.Fatalf("sessions closed before the response: %v", got)
	}
	after.Run()
	if got := reg.closedFabrics(); len(got) != 1 || got[0] != 2 {
		t.Fatalf("closed %v after the response, want [2]", got)
	}
	b.EmitFabricRemoved(context.Background(), 3)
	if got := reg.closedFabrics(); len(got) != 2 || got[1] != 3 {
		t.Fatalf("closed %v outside a command, want fabric 3 at once", got)
	}
}

// adoptingRegistry records AdoptFabricIndex calls.
type adoptingRegistry struct {
	fakeSessionRegistry
	mu      sync.Mutex
	adopted map[datatype.SessionID]uint8
}

func (r *adoptingRegistry) AdoptFabricIndex(sessionID datatype.SessionID, fabricIndex datatype.FabricIndex) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.adopted == nil {
		r.adopted = map[datatype.SessionID]uint8{}
	}
	r.adopted[sessionID] = uint8(fabricIndex)
	return nil
}

// TestAddNOCOverPASEAdoptsTheSession pins matter.js
// OperationalCredentialsServer.addNoc (`session.fabric = fabric` for a
// PASE session): a successful AddNOC moves its PASE session onto the new
// fabric; a CASE session, a failed AddNOC and other commands do not
// (TC-CGEN-2.4).
func TestAddNOCOverPASEAdoptsTheSession(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	reg := &adoptingRegistry{}
	b.AttachSessionRegistry(reg)
	b.AttachSessionLookup(mustSessionLookup(t, noSession, paseIs5))
	if err := b.AttachRootClusters([]contract.ClusterServer{fabricsOperationalCredentials{fabrics: []datatype.FabricIndex{3}}}); err != nil {
		t.Fatal(err)
	}
	// OperationalCredentials calls AdoptFabric only for a successful
	// AddNOC (cluster/core); the bridge moves a PASE session only.
	if err := (commissioningSession{b: b, sessionID: 6}).AdoptFabric(3); err != nil {
		t.Fatalf("a CASE session: %v, want it left as it is without an error", err)
	}
	if err := (commissioningSession{b: b, sessionID: 0}).AdoptFabric(3); err != nil {
		t.Fatalf("the unsecured id: %v, want it left as it is without an error", err)
	}
	if len(reg.adopted) != 0 {
		t.Fatalf("adopted %v from a CASE session or the unsecured id", reg.adopted)
	}
	if err := (commissioningSession{b: b, sessionID: 5}).AdoptFabric(3); err != nil {
		t.Fatal(err)
	}
	if reg.adopted[5] != 3 {
		t.Fatalf("adopted %v, want PASE session 5 on fabric 3", reg.adopted)
	}
}
