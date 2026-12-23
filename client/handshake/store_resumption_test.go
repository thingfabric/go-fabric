// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestStoreResumptionOneRecordForBothRoles: the client's record lands in
// the store's one row per peer with its session parameters and CATs, and a
// row the responder wrote (no session parameters) is the client's record
// too — matter.js keeps one record per peer for both roles
// (SessionManager.ts:263, :988-1000; CaseClient.ts:128, :379;
// CaseServer.ts:117, :226, :367 at effbe2151).
func TestStoreResumptionOneRecordForBothRoles(t *testing.T) {
	t.Parallel()
	st := memstore.New()
	key := make([]byte, 65)
	key[0] = 0x04
	fi, err := st.AddFabric(context.Background(), store.FabricRecord{FabricID: 0x1002, NodeID: 0x2002, RootPublicKey: key, RootCert: []byte{0x15, 0x18}, VendorID: 0xFFF1})
	if err != nil {
		t.Fatal(err)
	}
	rs := handshake.NewStoreResumption(st)
	peer := exchange.PeerAddress{FabricIndex: fi, NodeID: 0xABCD}
	if _, ok, _ := rs.FindResumptionRecord(context.Background(), peer); ok {
		t.Fatal("a record before any was saved")
	}
	if ok, err := rs.DeleteResumptionRecord(context.Background(), peer); ok || err != nil {
		t.Fatalf("delete of none = %v, %v", ok, err)
	}

	params := sessionparams.Parameters{SessionIdleInterval: 800, SessionActiveInterval: 350, SessionActiveThreshold: 4000, MaxPathsPerInvoke: 4, SupportedTransports: 1 << 1, MaxTCPMessageSize: 64000}
	written := handshake.ResumptionRecord{
		Peer:                  peer,
		SharedSecret:          bytes.Repeat([]byte{0x5A}, 32),
		ResumptionID:          bytes.Repeat([]byte{0x01}, 16),
		SessionParameters:     params,
		CaseAuthenticatedTags: []uint32{0x00010001},
		Initiator:             true,
	}
	if err := rs.SaveResumptionRecord(context.Background(), written); err != nil {
		t.Fatal(err)
	}
	// The responder reads the client's record by id; the store holds its
	// role, which keeps it out of the per-fabric cap.
	row, err := st.GetResumptionByID(context.Background(), written.ResumptionID)
	if err != nil || row.FabricIndex != fi || row.PeerNodeID != 0xABCD || row.SessionParameters != params || !slices.Equal(row.CASEAuthTags, written.CaseAuthenticatedTags) || !row.Initiator {
		t.Fatalf("store row %+v, %v", row, err)
	}
	for name, find := range map[string]func() (handshake.ResumptionRecord, bool, error){
		"by peer": func() (handshake.ResumptionRecord, bool, error) {
			return rs.FindResumptionRecord(context.Background(), peer)
		},
		"by id": func() (handshake.ResumptionRecord, bool, error) {
			return rs.FindByResumptionID(context.Background(), written.ResumptionID)
		},
	} {
		got, ok, err := find()
		if err != nil || !ok || got.Peer != peer || !bytes.Equal(got.SharedSecret, written.SharedSecret) || !bytes.Equal(got.ResumptionID, written.ResumptionID) ||
			got.SessionParameters != params || !slices.Equal(got.CaseAuthenticatedTags, written.CaseAuthenticatedTags) || !got.Initiator {
			t.Errorf("%s: %+v, %v", name, got, ok)
		}
	}

	// The responder replaces the row (no session parameters): the client
	// reads that one.
	responder := store.ResumptionRecord{FabricIndex: fi, PeerNodeID: 0xABCD, ResumptionID: bytes.Repeat([]byte{0x02}, 16), SharedSecret: bytes.Repeat([]byte{0x6B}, 32)}
	if err := st.UpsertResumption(context.Background(), responder); err != nil {
		t.Fatal(err)
	}
	got, ok, _ := rs.FindResumptionRecord(context.Background(), peer)
	if !ok || !bytes.Equal(got.ResumptionID, responder.ResumptionID) || got.SessionParameters != (sessionparams.Parameters{}) || got.CaseAuthenticatedTags != nil || got.Initiator {
		t.Fatalf("after the responder's save: %+v, %v", got, ok)
	}
	if ok, err := rs.DeleteResumptionRecord(context.Background(), peer); !ok || err != nil {
		t.Fatalf("delete = %v, %v", ok, err)
	}
	if _, err := st.GetResumptionByPeer(context.Background(), fi, 0xABCD); err == nil {
		t.Error("the row survived the delete")
	}
}

// unopenedResumption is a store.Resumption whose record of the peer is
// stored but does not open (store.ErrUnseal), as a sealed store's row
// under another key; it counts the removals.
type unopenedResumption struct {
	store.Resumption
	removed int
}

func (*unopenedResumption) GetResumptionByPeer(context.Context, datatype.FabricIndex, datatype.NodeID) (store.ResumptionRecord, error) {
	return store.ResumptionRecord{}, store.ErrUnseal
}

func (u *unopenedResumption) RemoveResumption(context.Context, datatype.FabricIndex, datatype.NodeID) (bool, error) {
	u.removed++
	return true, nil
}

// TestStoreResumptionDeletesARecordThatDoesNotOpen: forgetting a peer
// removes its stored record even when the record does not open; only a
// missing record is reported as none.
func TestStoreResumptionDeletesARecordThatDoesNotOpen(t *testing.T) {
	t.Parallel()
	st := &unopenedResumption{}
	ok, err := handshake.NewStoreResumption(st).DeleteResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: 1, NodeID: 0xABCD})
	if err != nil || !ok {
		t.Errorf("DeleteResumptionRecord = %v, %v; want true, nil", ok, err)
	}
	if st.removed != 1 {
		t.Errorf("RemoveResumption ran %d times, want once", st.removed)
	}
}

func (*unopenedResumption) GetResumptionByID(context.Context, []byte) (store.ResumptionRecord, error) {
	return store.ResumptionRecord{}, store.ErrUnseal
}

// TestStoreResumptionLookupReportsAStoreError: a lookup the store cannot
// answer returns the store's error, not "no record"; a missing record is
// found false with no error.
func TestStoreResumptionLookupReportsAStoreError(t *testing.T) {
	t.Parallel()
	peer := exchange.PeerAddress{FabricIndex: 1, NodeID: 0xABCD}
	rs := handshake.NewStoreResumption(&unopenedResumption{})
	if _, ok, err := rs.FindResumptionRecord(context.Background(), peer); ok || !errors.Is(err, store.ErrUnseal) {
		t.Errorf("by peer = %v, %v; want false, ErrUnseal", ok, err)
	}
	if _, ok, err := rs.FindByResumptionID(context.Background(), make([]byte, 16)); ok || !errors.Is(err, store.ErrUnseal) {
		t.Errorf("by id = %v, %v; want false, ErrUnseal", ok, err)
	}
	empty := handshake.NewStoreResumption(memstore.New())
	if _, ok, err := empty.FindResumptionRecord(context.Background(), peer); ok || err != nil {
		t.Errorf("missing by peer = %v, %v; want false, nil", ok, err)
	}
	if _, ok, err := empty.FindByResumptionID(context.Background(), make([]byte, 16)); ok || err != nil {
		t.Errorf("missing by id = %v, %v; want false, nil", ok, err)
	}
}

// TestStoreResumptionDeleteReportsPresence: a delete says whether there was a
// record, and of several at once one says so.
func TestStoreResumptionDeleteReportsPresence(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), memstore.New()
	key := make([]byte, 65)
	key[0] = 0x04
	fi, err := st.AddFabric(ctx, store.FabricRecord{FabricID: 0x1002, NodeID: 0x2002, RootPublicKey: key, RootCert: []byte{0x15, 0x18}, VendorID: 0xFFF1})
	if err != nil {
		t.Fatal(err)
	}
	rs, peer := handshake.NewStoreResumption(st), exchange.PeerAddress{FabricIndex: fi, NodeID: 0xABCD}
	if removed, err := rs.DeleteResumptionRecord(ctx, peer); removed || err != nil {
		t.Errorf("without a record: %v, %v; want false, nil", removed, err)
	}
	if err := rs.SaveResumptionRecord(ctx, handshake.ResumptionRecord{Peer: peer, ResumptionID: make([]byte, 16), SharedSecret: make([]byte, 32)}); err != nil {
		t.Fatal(err)
	}
	var reported atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if removed, err := rs.DeleteResumptionRecord(ctx, peer); err != nil {
				t.Error(err)
			} else if removed {
				reported.Add(1)
			}
		})
	}
	wg.Wait()
	if n := reported.Load(); n != 1 {
		t.Errorf("%d deletes report the one record, want 1", n)
	}
}
