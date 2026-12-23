// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package memstore is an in-memory [endpoint.Store]: endpoint/sqlitestore's
// allocation rules, held in a map under a mutex.
//
// Endpoint numbers are the one piece of bridge state a controller never
// re-reads (endpoint/sqlitestore's package doc), so this store is right only
// for as long as the process lives: within it, a number is never reissued
// while the counter has not wrapped, exactly as in SQLite; across a restart
// every number is forgotten. Use it for tests and for a node whose
// controllers are commissioned again after each start — the pairing of
// store/memstore for the credentials.
//
//	cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
//
// with this package imported as epmem.
//
// The allocation mirrors matter.js
// packages/node/src/storage/server/ServerEndpointStores.ts assignNumber
// (:101-103, :156-158, :170-183), as sqlitestore does.
package memstore

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
)

// endpointIDMin is sqlitestore's lower bound on a number placed by hand: a
// stored number lies in [1, endpoint.LastBridgedEndpoint]; fresh allocation
// starts at endpoint.FirstBridgedEndpoint, after the Aggregator.
const endpointIDMin datatype.EndpointNumber = 1

// Store is the in-memory [endpoint.Store]. The zero value is not usable;
// call [New].
type Store struct {
	mu   sync.Mutex
	rows map[string]endpoint.Record // by rendered key, as sqlitestore keys them
	byID map[datatype.EndpointNumber]string
	// next is the allocation counter in [2, 65535], rewound only by
	// EraseEndpoints.
	next datatype.EndpointNumber
	// highest is the highest number a row holds, 0 for none.
	highest datatype.EndpointNumber
}

var _ endpoint.Store = (*Store)(nil)

// New returns an empty store whose first allocated number is 2.
func New() *Store {
	return &Store{rows: map[string]endpoint.Record{}, byID: map[datatype.EndpointNumber]string{}, next: endpoint.FirstBridgedEndpoint}
}

// GetEndpoint implements [endpoint.Store].
func (s *Store) GetEndpoint(_ context.Context, key endpoint.SourceKey) (endpoint.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.rows[key.String()]
	if !ok {
		return endpoint.Record{}, endpoint.ErrNotFound
	}
	rec.Key = key
	return rec, nil
}

// UpsertEndpointAssigning implements [endpoint.Store]: a known key keeps
// its number and takes rec's scope and device type; a new key takes
// rec.EndpointID (lifting the counter past it) or, when that is 0, the
// next free number from the counter, wrapping to 2 after 65534
// ([endpoint.AllocateNumber]); a full range is
// [endpoint.ErrEndpointsExhausted].
func (s *Store) UpsertEndpointAssigning(_ context.Context, rec endpoint.Record) (datatype.EndpointNumber, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := rec.Key.String()
	if old, ok := s.rows[k]; ok {
		rec.EndpointID = old.EndpointID
		s.rows[k] = rec
		return rec.EndpointID, nil
	}
	if rec.EndpointID != 0 {
		if rec.EndpointID < endpointIDMin || rec.EndpointID > endpoint.LastBridgedEndpoint {
			return 0, fmt.Errorf("memstore: endpoint id %d is outside [%d, %d]", rec.EndpointID, endpointIDMin, endpoint.LastBridgedEndpoint)
		}
		if holder, taken := s.byID[rec.EndpointID]; taken {
			return 0, fmt.Errorf("memstore: endpoint id %d is held by %q", rec.EndpointID, holder)
		}
		s.next = max(s.next, rec.EndpointID+1)
	} else {
		id, err := endpoint.AllocateNumber(s.next, s.highest, s.firstFree)
		if err != nil {
			return 0, err
		}
		s.next = id + 1
		rec.EndpointID = id
	}
	s.rows[k] = rec
	s.byID[rec.EndpointID] = k
	s.highest = max(s.highest, rec.EndpointID)
	return rec.EndpointID, nil
}

// firstFree is the lowest number in [lo, hi] no row holds, or 0.
func (s *Store) firstFree(lo, hi datatype.EndpointNumber) (datatype.EndpointNumber, error) {
	for n := uint32(lo); n <= uint32(hi); n++ {
		if _, taken := s.byID[datatype.EndpointNumber(n)]; !taken { //nolint:gosec // hi <= 65534
			return datatype.EndpointNumber(n), nil //nolint:gosec // as above
		}
	}
	return 0, nil
}

// ListEndpoints implements [endpoint.Store]: by endpoint number ascending;
// an empty scope lists every scope.
func (s *Store) ListEndpoints(_ context.Context, scope string) ([]endpoint.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []endpoint.Record
	for _, rec := range s.rows {
		if scope == "" || rec.Scope == scope {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].EndpointID < out[j].EndpointID })
	return out, nil
}

// EraseEndpoints implements [endpoint.Store]: every record goes and the
// counter restarts at the first bridged number, as sqlitestore's does
// (matter.js ServerEndpointStores.ts erase, :63-77).
func (s *Store) EraseEndpoints(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = map[string]endpoint.Record{}
	s.byID = map[datatype.EndpointNumber]string{}
	s.next = endpoint.FirstBridgedEndpoint
	s.highest = 0
	return nil
}

// RemoveEndpoint implements [endpoint.Store]; a missing key is no error.
// The number is not handed out again until the counter wraps.
func (s *Store) RemoveEndpoint(_ context.Context, key endpoint.SourceKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key.String()
	if rec, ok := s.rows[k]; ok {
		delete(s.byID, rec.EndpointID)
		delete(s.rows, k)
		if rec.EndpointID == s.highest {
			s.highest = 0
			for id := range s.byID {
				s.highest = max(s.highest, id)
			}
		}
	}
	return nil
}
