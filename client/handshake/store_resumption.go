// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake

import (
	"context"
	"errors"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/store"
)

// StoreResumption is a [ResumptionStore] over the store's resumption
// records ([store.Resumption]): the one record per peer — fabric index and
// node id — that the node's CASE responder reads and writes, read and
// written by the CASE client too. A field of the record's session
// parameters that is zero is absent ([store.ResumptionRecord]); a
// resumption takes the unsecured session's parameters for it — what is
// assumed of the peer for the handshake's exchange (case.go, the resume
// branch) — overlaid by the record's and then by those the peer states in
// Sigma2Resume (matter.js CaseClient.ts:184-188 at effbe2151). Each save
// replaces the peer's record, whichever role made it, and stores the role
// of the save ([ResumptionRecord].Initiator): the store caps each role per
// fabric on its own (16 responder records, 1024 client records), so the
// responder's records never evict the client's, nor the reverse.
//
// matter.js keeps one resumption record per peer address for both roles:
// packages/protocol/src/session/SessionManager.ts:263 at effbe2151, read by
// the CASE client by address (session/case/CaseClient.ts:128) and by the
// responder by id (CaseServer.ts:117), saved by both (CaseClient.ts:379;
// CaseServer.ts:226, :367) through saveResumptionRecord
// (SessionManager.ts:988-1000).
//
// Each call runs on the caller's context. A lookup's
// [store.ErrResumptionNotFound] is no record; any other store error is
// returned as one, for the caller to log ([ResumptionStore]).
type StoreResumption struct {
	st store.Resumption
}

// NewStoreResumption returns the [ResumptionStore] over st.
func NewStoreResumption(st store.Resumption) *StoreResumption { return &StoreResumption{st: st} }

var _ ResumptionStore = (*StoreResumption)(nil)

// FindResumptionRecord implements [ResumptionStore].
func (s *StoreResumption) FindResumptionRecord(ctx context.Context, peer exchange.PeerAddress) (ResumptionRecord, bool, error) {
	return found(s.st.GetResumptionByPeer(ctx, peer.FabricIndex, peer.NodeID))
}

// FindByResumptionID implements [ResumptionStore].
func (s *StoreResumption) FindByResumptionID(ctx context.Context, id []byte) (ResumptionRecord, bool, error) {
	return found(s.st.GetResumptionByID(ctx, id))
}

// found is the client's form of a store lookup: a miss
// ([store.ErrResumptionNotFound]) is no record and no error.
func found(rec store.ResumptionRecord, err error) (ResumptionRecord, bool, error) {
	switch {
	case errors.Is(err, store.ErrResumptionNotFound):
		return ResumptionRecord{}, false, nil
	case err != nil:
		return ResumptionRecord{}, false, err
	}
	return recordFromStore(rec), true, nil
}

// SaveResumptionRecord implements [ResumptionStore].
func (s *StoreResumption) SaveResumptionRecord(ctx context.Context, rec ResumptionRecord) error {
	return s.st.UpsertResumption(ctx, store.ResumptionRecord{
		FabricIndex:       rec.Peer.FabricIndex,
		PeerNodeID:        rec.Peer.NodeID,
		ResumptionID:      append([]byte(nil), rec.ResumptionID...),
		SharedSecret:      append([]byte(nil), rec.SharedSecret...),
		CASEAuthTags:      append([]uint32(nil), rec.CaseAuthenticatedTags...),
		SessionParameters: rec.SessionParameters,
		Initiator:         rec.Initiator,
	})
}

// DeleteResumptionRecord implements [ResumptionStore]. Only a missing
// record is none: a stored record that does not read — one a sealed store
// cannot open ([store.ErrUnseal]), or any other read error — is removed
// and reported as one.
func (s *StoreResumption) DeleteResumptionRecord(ctx context.Context, peer exchange.PeerAddress) (bool, error) {
	if _, err := s.st.GetResumptionByPeer(ctx, peer.FabricIndex, peer.NodeID); errors.Is(err, store.ErrResumptionNotFound) {
		return false, nil
	}
	if err := s.st.RemoveResumption(ctx, peer.FabricIndex, peer.NodeID); err != nil {
		return false, err
	}
	return true, nil
}

// recordFromStore is the client's form of a stored record.
func recordFromStore(rec store.ResumptionRecord) ResumptionRecord {
	var cats []uint32
	if len(rec.CASEAuthTags) > 0 {
		cats = append(cats, rec.CASEAuthTags...)
	}
	return ResumptionRecord{
		Peer:                  exchange.PeerAddress{FabricIndex: rec.FabricIndex, NodeID: rec.PeerNodeID},
		SharedSecret:          append([]byte(nil), rec.SharedSecret...),
		ResumptionID:          append([]byte(nil), rec.ResumptionID...),
		SessionParameters:     rec.SessionParameters,
		CaseAuthenticatedTags: cats,
		Initiator:             rec.Initiator,
	}
}
