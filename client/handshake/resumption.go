// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/client/exchange"

	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// ResumptionRecord is what a CASE client keeps of its last session with a
// peer to resume the next one — matter.js ResumptionRecord
// (session/SessionManager.ts:96-98, stored by :988-1006; built at
// CaseClient.ts:360-367, updated at :217-218, all at effbe2151).
type ResumptionRecord struct {
	// Peer is the peer the record belongs to.
	Peer exchange.PeerAddress
	// SharedSecret is the ECDH shared secret of the session.
	SharedSecret []byte
	// ResumptionID is the responder's resumption id (16 bytes).
	ResumptionID []byte
	// SessionParameters is the peer's parameters of the session.
	SessionParameters sessionparams.Parameters
	// CaseAuthenticatedTags are the peer's CATs, lifted from its NOC at
	// the full handshake on either side (CaseClient.ts:360-367,
	// CaseServer.ts:357-364 at effbe2151); a resumed session carries them
	// forward as its own.
	CaseAuthenticatedTags []uint32
	// Initiator is the role that saved the record: true when the CASE
	// client ([CASE]) saved it, false when the responder ([CASEServer])
	// did. Each sets it on its save, whatever role a resumed record came
	// from. [StoreResumption] stores it as [store.ResumptionRecord]'s
	// Initiator, which keeps the client's records out of the store's
	// per-fabric cap (review II, R2-P7-sec-01, owner decision 270).
	Initiator bool
}

// ResumptionStore keeps resumption records by peer. A peer set uses it
// too: its DeleteResumptionRecord serves the NoSharedTrustRoots retry
// (PeerConnection.ts:750-754) and peer.Peer.Delete (Peer.ts:523-532),
// both at effbe2151.
//
// Every method takes the caller's context first; a store that does I/O
// bounds it by ctx. A lookup tells a missing record (found false, nil
// error) from a store that could not answer (a non-nil error): the CASE
// client and responder log the latter and go on with a full CASE, which
// a missing record leads to as well — unless ctx is done, which ends the
// handshake (review wave B, #7).
type ResumptionStore interface {
	// FindResumptionRecord returns the record of peer; found is false
	// when the store holds none.
	FindResumptionRecord(ctx context.Context, peer exchange.PeerAddress) (rec ResumptionRecord, found bool, err error)
	// FindByResumptionID returns the record whose resumption id is id;
	// found is false when the store holds none — matter.js
	// SessionManager.findResumptionRecordById
	// (session/SessionManager.ts:972-978 at effbe2151), a lookup in
	// #resumptionRecordsById (:974); the CASE responder looks a resuming
	// Sigma1 up with it (CaseServer.ts:115-118 at effbe2151).
	FindByResumptionID(ctx context.Context, id []byte) (rec ResumptionRecord, found bool, err error)
	// SaveResumptionRecord stores rec, replacing the peer's earlier one.
	SaveResumptionRecord(ctx context.Context, rec ResumptionRecord) error
	// DeleteResumptionRecord forgets the record of peer and reports
	// whether there was one — matter.js SessionManager.deleteResumptionRecord
	// (session/SessionManager.ts:569-577 at effbe2151), for the
	// NoSharedTrustRoots retry (PeerConnection.ts:750-754) and a peer's
	// deletion (Peer.ts:523-532).
	DeleteResumptionRecord(ctx context.Context, peer exchange.PeerAddress) (bool, error)
}

// MemoryResumptionStore is a [ResumptionStore] in memory. The zero value
// is ready to use; it is safe for concurrent use.
type MemoryResumptionStore struct {
	// mu guards records.
	mu      sync.Mutex
	records map[exchange.PeerAddress]ResumptionRecord
}

// FindResumptionRecord implements [ResumptionStore].
func (s *MemoryResumptionStore) FindResumptionRecord(_ context.Context, peer exchange.PeerAddress) (ResumptionRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[peer]
	return rec.clone(), ok, nil
}

// FindByResumptionID implements [ResumptionStore].
func (s *MemoryResumptionStore) FindByResumptionID(_ context.Context, id []byte) (ResumptionRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for peer := range s.records {
		if bytes.Equal(s.records[peer].ResumptionID, id) {
			return s.records[peer].clone(), true, nil
		}
	}
	return ResumptionRecord{}, false, nil
}

// SaveResumptionRecord implements [ResumptionStore].
func (s *MemoryResumptionStore) SaveResumptionRecord(_ context.Context, rec ResumptionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records == nil {
		s.records = make(map[exchange.PeerAddress]ResumptionRecord)
	}
	s.records[rec.Peer] = rec.clone()
	return nil
}

// DeleteResumptionRecord implements [ResumptionStore].
func (s *MemoryResumptionStore) DeleteResumptionRecord(_ context.Context, peer exchange.PeerAddress) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.records[peer]
	delete(s.records, peer)
	return ok, nil
}

func (r ResumptionRecord) clone() ResumptionRecord {
	r.SharedSecret = append([]byte(nil), r.SharedSecret...)
	r.ResumptionID = append([]byte(nil), r.ResumptionID...)
	r.CaseAuthenticatedTags = append([]uint32(nil), r.CaseAuthenticatedTags...)
	return r
}

// lookupResumption runs a resumption record lookup for a CASE handshake
// and returns the record, or nil for a full CASE. A store that could not
// answer is logged at Warn under event and read as no record: the
// handshake goes on as a full CASE, the stronger check, as it does
// without a record (review wave B, WB-7). matter.js knows no failing
// lookup — its records are in-memory maps — so this is no mirror. A done
// ctx ends the handshake with ctx's error instead.
func lookupResumption(ctx context.Context, log *slog.Logger, event string, find func() (ResumptionRecord, bool, error)) (*ResumptionRecord, error) {
	rec, ok, err := find()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("handshake: resumption lookup: %w", context.Cause(ctx))
		}
		log.WarnContext(ctx, event, slog.Any("err", err))
		return nil, nil
	}
	if !ok {
		return nil, nil
	}
	return &rec, nil
}
