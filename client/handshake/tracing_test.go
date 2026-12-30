// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package handshake_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/route"
)

// handshakeSpans returns the spans named name, each a client span.
func handshakeSpans(t *testing.T, rec *tracetest.Recorder, name string, want int) []tracetest.Record {
	t.Helper()
	spans := rec.Named(name)
	if len(spans) != want {
		t.Fatalf("%d %s spans, want %d (all %+v)", len(spans), name, want, rec.Spans())
	}
	for _, sp := range spans {
		if sp.Kind != contract.SpanClient {
			t.Errorf("%s kind %v, want client", name, sp.Kind)
		}
	}
	return spans
}

// TestPASESpan: a PASE through a manager with a tracer is a matter.pase
// span with the session's id, the handshake's reliable sends its
// children; a wrong passcode fails it with ErrPasscodeMismatch.
func TestPASESpan(t *testing.T) {
	t.Parallel()
	_, addr := startNode(t)
	rec := tracetest.New(t)
	m, _ := newManagerWith(t, exchange.Config{Version: versiontest.Profile(), Tracer: rec})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := handshake.PASE(ctx, m, route.FromUDPAddr(addr), testPasscode+1, handshake.PASEOptions{}); !errors.Is(err, handshake.ErrPasscodeMismatch) {
		t.Fatalf("PASE with a wrong passcode = %v", err)
	}
	s, err := handshake.PASE(ctx, m, route.FromUDPAddr(addr), testPasscode, handshake.PASEOptions{})
	if err != nil {
		t.Fatalf("PASE: %v", err)
	}
	spans := handshakeSpans(t, rec, contract.SpanPASE, 2)
	if !errors.Is(spans[0].Err, handshake.ErrPasscodeMismatch) {
		t.Errorf("failed PASE span err %v, want ErrPasscodeMismatch", spans[0].Err)
	}
	if spans[1].Err != nil || spans[1].Attrs[contract.TraceSessionID].Int64() != int64(s.ID()) {
		t.Errorf("PASE span err %v session_id %v, want none and %d", spans[1].Err, spans[1].Attrs[contract.TraceSessionID], s.ID())
	}
	children := 0
	for _, sp := range rec.Named(contract.SpanMRPSend) {
		if sp.Parent == spans[1].ID {
			children++
		}
	}
	// PBKDFParamRequest, Pake1, Pake3.
	if children != 3 {
		t.Errorf("%d matter.mrp.send children of the PASE span, want 3", children)
	}
	m.CloseSession(ctx, s)
	rec.RequireEnded(t)
}

// TestCASESpan: a CASE is a matter.case span with the fabric, the
// peer's node id and whether it resumed; a CASE to a node that does not
// answer it fails its span.
func TestCASESpan(t *testing.T) {
	t.Parallel()
	n, addr, fabric := commissionedNode(t, nil)
	rec := tracetest.New(t)
	m, _ := newManagerWith(t, exchange.Config{Version: versiontest.Profile(), Tracer: rec})
	store := &handshake.MemoryResumptionStore{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, _, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID, handshake.CASEOptions{Resumption: store})
	if err != nil {
		t.Fatalf("CASE: %v", err)
	}
	record, _, _ := store.FindResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID})
	awaitNodeRecord(t, n, record.ResumptionID)
	s2, resumed, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID, handshake.CASEOptions{Resumption: store})
	if err != nil || !resumed {
		t.Fatalf("second CASE resumed=%v: %v", resumed, err)
	}
	if _, _, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID+1, handshake.CASEOptions{}); err == nil {
		t.Fatal("CASE to an unknown node succeeded")
	}
	spans := handshakeSpans(t, rec, contract.SpanCASE, 3)
	for i, want := range []struct {
		session *exchange.Session
		resumed bool
	}{{s, false}, {s2, true}} {
		sp := spans[i]
		if sp.Err != nil || sp.Attrs[contract.TraceResumed].Bool() != want.resumed ||
			sp.Attrs[contract.TraceSessionID].Int64() != int64(want.session.ID()) ||
			sp.Attrs[contract.TraceFabricIndex].Int64() != 1 ||
			sp.Attrs[contract.TraceNodeID].Uint64() != uint64(testNodeID) {
			t.Errorf("CASE span %d: err %v attrs %v", i, sp.Err, sp.Attrs)
		}
	}
	if spans[2].Err == nil {
		t.Error("the failed CASE's span is not failed")
	}
	if _, ok := spans[2].Attrs[contract.TraceResumed]; ok {
		t.Error("the failed CASE's span reports resumed")
	}
	m.CloseSession(ctx, s)
	m.CloseSession(ctx, s2)
	rec.RequireEnded(t)
}
