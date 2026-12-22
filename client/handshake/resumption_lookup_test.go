// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package handshake_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/transport/route"
)

// lockedBuffer is a log sink safe for the handshake's goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// failingLookupStore is a resumption store whose lookup by peer fails:
// before it answers it runs onFind, then returns err.
type failingLookupStore struct {
	*handshake.MemoryResumptionStore
	err    error
	onFind func()
}

func (s failingLookupStore) FindResumptionRecord(context.Context, exchange.PeerAddress) (handshake.ResumptionRecord, bool, error) {
	if s.onFind != nil {
		s.onFind()
	}
	return handshake.ResumptionRecord{}, false, s.err
}

var errLookup = errors.New("test: resumption store unavailable")

// TestCASEResumptionLookupErrorIsAFullCASE: the CASE client holds a record
// the node would resume from, but the store cannot answer the lookup — the
// handshake is a full CASE and the failure is logged, not read silently as
// no record (review wave B, #7, WB-7).
func TestCASEResumptionLookupErrorIsAFullCASE(t *testing.T) {
	t.Parallel()
	n, addr, fabric := commissionedNode(t, nil)
	m, _ := newManager(t)
	store := &handshake.MemoryResumptionStore{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, _, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID, handshake.CASEOptions{Resumption: store})
	if err != nil {
		t.Fatalf("CASE: %v", err)
	}
	record, ok, err := store.FindResumptionRecord(ctx, exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID})
	if err != nil || !ok {
		t.Fatalf("no record after the first CASE: %v", err)
	}
	awaitNodeRecord(t, n, record.ResumptionID)

	var logs lockedBuffer
	s2, resumed, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID, handshake.CASEOptions{
		Resumption: failingLookupStore{MemoryResumptionStore: store, err: errLookup},
		Logger:     slog.New(slog.NewTextHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatalf("CASE with a failing lookup: %v", err)
	}
	if resumed || s2.Resumed() {
		t.Fatal("resumed although the lookup failed")
	}
	if out := logs.String(); !strings.Contains(out, "matter.controller.case.resumption_lookup_failed") || !strings.Contains(out, errLookup.Error()) {
		t.Fatalf("the failed lookup left no trace in the log: %q", out)
	}
	readNodeLabel(t, m, s2)
	m.CloseSession(ctx, s)
	m.CloseSession(ctx, s2)
}

// TestCASEResumptionLookupEndsWithItsContext: a lookup that fails because
// the handshake's context ended ends the handshake with that context's
// error; no full CASE starts.
func TestCASEResumptionLookupEndsWithItsContext(t *testing.T) {
	t.Parallel()
	_, addr, fabric := commissionedNode(t, nil)
	m, rec := newManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, _, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID, handshake.CASEOptions{
		Resumption: failingLookupStore{MemoryResumptionStore: &handshake.MemoryResumptionStore{}, err: errLookup, onFind: cancel},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("CASE = %v, want context.Canceled", err)
	}
	if n := len(rec.unsecuredStatusReports()); n != 0 {
		t.Fatalf("%d status reports sent for a handshake its caller ended", n)
	}
}

// TestCASEServerResumptionLookupErrorIsAFullCASE: the responder's store
// cannot answer a resuming Sigma1's lookup — the responder answers with a
// full CASE (Sigma2, not Sigma2_Resume) and logs the failure.
func TestCASEServerResumptionLookupErrorIsAFullCASE(t *testing.T) {
	t.Parallel()
	r := newResponderRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
		t.Fatalf("first CASE: %v", err)
	}
	r.accepted(t)
	if _, ok, _ := r.nodeStore.FindResumptionRecord(ctx, exchange.PeerAddress{FabricIndex: 3, NodeID: controllerNodeID}); !ok {
		t.Fatal("the node holds no record to offer")
	}
	failure := errLookup
	r.findErr.Store(&failure)
	client, resumed, err := r.open(ctx, r.nodeFabric)
	if err != nil {
		t.Fatalf("CASE with a failing responder lookup: %v", err)
	}
	server := r.accepted(t)
	if resumed || client.Resumed() || server.Resumed() {
		t.Fatal("resumed although the responder's lookup failed")
	}
	if out := r.logs.String(); !strings.Contains(out, "matter.controller.case_server.resumption_lookup_failed") || !strings.Contains(out, errLookup.Error()) {
		t.Fatalf("the failed lookup left no trace in the log: %q", out)
	}
	ping(t, r.nodeMgr, client)
}
