// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package groups

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/aesccm"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// memStore is an in-memory [Store].
type memStore struct {
	mu      sync.Mutex
	fabrics map[datatype.FabricIndex]store.FabricRecord
	sets    map[datatype.FabricIndex][]store.GroupKeySet
	maps    map[datatype.FabricIndex][]store.GroupKeyMapping
	table   map[datatype.FabricIndex]map[datatype.GroupID]store.GroupTableEntry
	gcast   map[datatype.FabricIndex]map[datatype.GroupID]store.GroupcastGroup
	failPut error
	// failList makes ListFabrics fail; failGet makes GetFabric fail.
	failList  bool
	listCalls int // ListFabrics calls
	failGet   error
	// failGetOf makes GetFabric fail for the fabrics it names.
	failGetOf map[uint8]error
	getCalls  int // GetFabric calls
	// meta is the matter_metadata counter table; failMeta / failMetaSet
	// make its reads / writes fail.
	meta        map[string]uint64
	metaWrites  int
	failMeta    error
	failMetaSet error
}

func newMemStore() *memStore {
	return &memStore{
		fabrics: map[datatype.FabricIndex]store.FabricRecord{}, sets: map[datatype.FabricIndex][]store.GroupKeySet{},
		maps: map[datatype.FabricIndex][]store.GroupKeyMapping{}, table: map[datatype.FabricIndex]map[datatype.GroupID]store.GroupTableEntry{},
		gcast: map[datatype.FabricIndex]map[datatype.GroupID]store.GroupcastGroup{},
	}
}

func (s *memStore) GetFabric(_ context.Context, idx datatype.FabricIndex) (store.FabricRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getCalls++
	if s.failGet != nil {
		return store.FabricRecord{}, s.failGet
	}
	if err := s.failGetOf[uint8(idx)]; err != nil {
		return store.FabricRecord{}, err
	}
	r, ok := s.fabrics[idx]
	if !ok {
		return store.FabricRecord{}, store.ErrFabricNotFound
	}
	return r, nil
}

func (s *memStore) ListFabrics(ctx context.Context) ([]store.FabricRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listCalls++
	if err := ctx.Err(); err != nil { // a store that honours its caller's context
		return nil, err
	}
	if s.failList {
		return nil, errors.New("memStore: list fabrics failed")
	}
	out := make([]store.FabricRecord, 0, len(s.fabrics))
	for idx := range s.fabrics {
		out = append(out, s.fabrics[idx])
	}
	return out, nil
}

func (s *memStore) ListGroupKeySets(_ context.Context, idx datatype.FabricIndex) ([]store.GroupKeySet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sets[idx]), nil
}

func (s *memStore) ListGroupKeyMappings(_ context.Context, idx datatype.FabricIndex) ([]store.GroupKeyMapping, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.maps[idx]), nil
}

func (s *memStore) ListGroupTable(_ context.Context, idx datatype.FabricIndex) ([]store.GroupTableEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.GroupTableEntry, 0, len(s.table[idx]))
	for _, e := range s.table[idx] {
		out = append(out, e)
	}
	return out, nil
}

func (s *memStore) UpsertGroupTableEntry(_ context.Context, e store.GroupTableEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failPut != nil {
		return s.failPut
	}
	if s.table[e.FabricIndex] == nil {
		s.table[e.FabricIndex] = map[datatype.GroupID]store.GroupTableEntry{}
	}
	e.Endpoints = slices.Clone(e.Endpoints)
	s.table[e.FabricIndex][e.GroupID] = e
	return nil
}

func (s *memStore) RemoveGroupTableEntry(_ context.Context, idx datatype.FabricIndex, gid datatype.GroupID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failPut != nil {
		return s.failPut
	}
	delete(s.table[idx], gid)
	return nil
}

func (s *memStore) ListGroupcastGroups(_ context.Context, idx datatype.FabricIndex) ([]store.GroupcastGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.GroupcastGroup, 0, len(s.gcast[idx]))
	for _, g := range s.gcast[idx] {
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b store.GroupcastGroup) int { return int(a.GroupID) - int(b.GroupID) })
	return out, nil
}

func (s *memStore) UpsertGroupcastGroup(_ context.Context, g store.GroupcastGroup) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failPut != nil {
		return s.failPut
	}
	if s.gcast[g.FabricIndex] == nil {
		s.gcast[g.FabricIndex] = map[datatype.GroupID]store.GroupcastGroup{}
	}
	s.gcast[g.FabricIndex][g.GroupID] = g
	return nil
}

func (s *memStore) RemoveGroupcastGroup(_ context.Context, idx datatype.FabricIndex, gid datatype.GroupID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failPut != nil {
		return s.failPut
	}
	delete(s.gcast[idx], gid)
	return nil
}

func (s *memStore) RemoveGroup(_ context.Context, idx datatype.FabricIndex, gid datatype.GroupID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failPut != nil {
		return s.failPut
	}
	delete(s.table[idx], gid)
	delete(s.gcast[idx], gid)
	return nil
}

func (s *memStore) addFabric(idx datatype.FabricIndex, fabricID datatype.FabricID, compressed [8]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fabrics[idx] = store.FabricRecord{FabricIndex: idx, FabricID: fabricID, CompressedID: compressed}
}

func (s *memStore) putKeySet(idx datatype.FabricIndex, ks store.GroupKeySet) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ks.FabricIndex = idx
	s.sets[idx] = slices.DeleteFunc(s.sets[idx], func(o store.GroupKeySet) bool { return o.GroupKeySetID == ks.GroupKeySetID })
	s.sets[idx] = append(s.sets[idx], ks)
}

func (s *memStore) mapGroup(idx datatype.FabricIndex, gid, ksID uint16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maps[idx] = slices.DeleteFunc(s.maps[idx], func(o store.GroupKeyMapping) bool { return o.GroupID == datatype.GroupID(gid) })
	s.maps[idx] = append(s.maps[idx], store.GroupKeyMapping{FabricIndex: idx, GroupID: datatype.GroupID(gid), GroupKeySetID: ksID})
}

// sealGroup builds a group message the way a controller sends one —
// matter.js GroupSession.encode: S flag and a 16-bit destination group,
// the Security Flags naming a group session (with P when privacy is on),
// the AEAD nonce from the Security Flags, the counter and the source node
// id, and the privacy obfuscation of the header past the Security Flags.
func sealGroup(tb testing.TB, opKey []byte, sessionID, groupID datatype.GroupID, source uint64, counter datatype.MessageCounter, privacy bool, plain []byte) []byte {
	tb.Helper()
	hdr := message.Header{
		SessionID: datatype.SessionID(sessionID), MessageCounter: counter,
		HasSourceNodeID: true, SourceNodeID: source,
		DestSize: message.DestGroup, DestGroupID: uint16(groupID),
		SessionType: message.SessionGroup, Privacy: privacy,
	}
	raw := headerBytes(hdr)
	nonce := make([]byte, aesccm.NonceSize)
	nonce[0] = raw[3]
	binary.LittleEndian.PutUint32(nonce[1:5], uint32(counter))
	binary.LittleEndian.PutUint64(nonce[5:13], source)
	ccm, err := aesccm.New(opKey)
	if err != nil {
		tb.Fatal(err)
	}
	sealed, err := ccm.Seal(nil, nonce, plain, raw)
	if err != nil {
		tb.Fatal(err)
	}
	out := append(slices.Clone(raw), sealed...)
	if privacy {
		pk, err := PrivacyKey(opKey)
		if err != nil {
			tb.Fatal(err)
		}
		region := out[4:len(raw)]
		mask, err := channel.PrivacyKeystream(pk, datatype.SessionID(sessionID), out[len(out)-aesccm.TagSize:], len(region))
		if err != nil {
			tb.Fatal(err)
		}
		if err := channel.ApplyPrivacyMask(mask, region); err != nil {
			tb.Fatal(err)
		}
	}
	return out
}

// imPayload is a group message's plaintext: an Interaction Model protocol
// header (initiator, InvokeRequest) followed by body. Decode fails a
// candidate whose payload header does not parse, so a message a test
// means to be accepted carries one.
func imPayload(body []byte) []byte {
	ph := message.ProtocolHeader{Initiator: true, Opcode: 0x08, ExchangeID: 1, ProtocolID: 0x0001}
	return append(headerBytes(ph), body...)
}

// GetMetadataCounter makes memStore a [CounterStore].
func (s *memStore) GetMetadataCounter(_ context.Context, key string) (value uint64, ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failMeta != nil {
		return 0, false, s.failMeta
	}
	value, ok = s.meta[key]
	return value, ok, nil
}

// SetMetadataCounter makes memStore a [CounterStore].
func (s *memStore) SetMetadataCounter(_ context.Context, key string, value uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failMetaSet != nil {
		return s.failMetaSet
	}
	if s.meta == nil {
		s.meta = map[string]uint64{}
	}
	s.meta[key] = value
	s.metaWrites++
	return nil
}

func (s *memStore) metaValue(key string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.meta[key]
	return v, ok
}

// window is the reception window of (key, source), created on first use;
// nil when the key's table is full ([Manager.receptionWindow]).
func window(m *Manager, key []byte, source uint64) *mrp.Window {
	w, _ := m.receptionWindow(opKey(key), source)
	return w
}
