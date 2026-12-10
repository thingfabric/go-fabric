// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package handshake

import (
	"bytes"
	"sync"

	"thingfabric.dev/go-fabric/client/exchange"

	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// ResumptionRecord is what a CASE client keeps of its last session with a
// peer to resume the next one — matter.js ResumptionRecord
// (session/SessionManager.ts:94-96, stored by :859-867; built at
// CaseClient.ts:357-364, updated at
// :216-217).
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
	// the full handshake on either side (CaseClient.ts:360-366,
	// CaseServer.ts at db021da0; matter.js #4884); a resumed session
	// carries them forward as its own.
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
// (PeerConnection.ts:681-685) and peer.Peer.Delete (Peer.ts:529-541).
type ResumptionStore interface {
	// FindResumptionRecord returns the record of peer, if any.
	FindResumptionRecord(peer exchange.PeerAddress) (ResumptionRecord, bool)
	// FindByResumptionID returns the record whose resumption id is id, if
	// any — matter.js SessionManager.findResumptionRecordById
	// (session/SessionManager.ts:880-886 at db021da0), a lookup in
	// #resumptionRecordsById (:882); the CASE responder looks a resuming
	// Sigma1 up with it (CaseServer.ts:113-116).
	FindByResumptionID(id []byte) (ResumptionRecord, bool)
	// SaveResumptionRecord stores rec, replacing the peer's earlier one.
	SaveResumptionRecord(rec ResumptionRecord) error
	// DeleteResumptionRecord forgets the record of peer and reports
	// whether there was one — matter.js SessionManager.deleteResumptionRecord
	// (session/SessionManager.ts:468-480), for the NoSharedTrustRoots retry
	// (PeerConnection.ts:681-685) and a peer's deletion (Peer.ts:529-541).
	DeleteResumptionRecord(peer exchange.PeerAddress) (bool, error)
}

// MemoryResumptionStore is a [ResumptionStore] in memory. The zero value
// is ready to use; it is safe for concurrent use.
type MemoryResumptionStore struct {
	// mu guards records.
	mu      sync.Mutex
	records map[exchange.PeerAddress]ResumptionRecord
}

// FindResumptionRecord implements [ResumptionStore].
func (s *MemoryResumptionStore) FindResumptionRecord(peer exchange.PeerAddress) (ResumptionRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[peer]
	return rec.clone(), ok
}

// FindByResumptionID implements [ResumptionStore].
func (s *MemoryResumptionStore) FindByResumptionID(id []byte) (ResumptionRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for peer := range s.records {
		if bytes.Equal(s.records[peer].ResumptionID, id) {
			return s.records[peer].clone(), true
		}
	}
	return ResumptionRecord{}, false
}

// SaveResumptionRecord implements [ResumptionStore].
func (s *MemoryResumptionStore) SaveResumptionRecord(rec ResumptionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records == nil {
		s.records = make(map[exchange.PeerAddress]ResumptionRecord)
	}
	s.records[rec.Peer] = rec.clone()
	return nil
}

// DeleteResumptionRecord implements [ResumptionStore].
func (s *MemoryResumptionStore) DeleteResumptionRecord(peer exchange.PeerAddress) (bool, error) {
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
