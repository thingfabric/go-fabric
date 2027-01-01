// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/mattercert"
	mstore "thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// ---- In-memory StoreFacade (opcreds + group key) ----

type fakeStore struct {
	mu        sync.RWMutex
	fabrics   map[datatype.FabricIndex]mstore.FabricRecord
	nextIdx   uint8
	identity  map[uint8]mstore.IdentityRecord
	groupKeys map[[2]uint64]mstore.GroupKeySet     // key: [fabric, gks-id]
	groupMaps map[[2]uint64]mstore.GroupKeyMapping // key: [fabric, group-id]
	// gmSeq orders the mappings as they were written (the written order a
	// store keeps); gmNext is the next sequence number.
	gmSeq    map[[2]uint64]uint64
	gmNext   uint64
	acls     map[uint8][]mstore.ACLEntry          // key: fabric
	table    map[[2]uint64]mstore.GroupTableEntry // key: [fabric, group-id]
	gcast    map[[2]uint64]mstore.GroupcastGroup  // key: [fabric, group-id]
	prior    map[uint8]fakePrior                  // key: fabric of a pending UpdateNOC
	settings map[string]string
	owed     []mstore.OwedFabricEvent
	owedID   uint64
}

// fakePrior is what a pending UpdateNOC replaced (store.Fabrics
// UpdateFabricCredentials).
type fakePrior struct {
	identity mstore.IdentityRecord
	fabric   mstore.FabricRecord
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		fabrics:   make(map[datatype.FabricIndex]mstore.FabricRecord),
		nextIdx:   1,
		identity:  make(map[uint8]mstore.IdentityRecord),
		groupKeys: make(map[[2]uint64]mstore.GroupKeySet),
		groupMaps: make(map[[2]uint64]mstore.GroupKeyMapping),
		gmSeq:     make(map[[2]uint64]uint64),
		acls:      make(map[uint8][]mstore.ACLEntry),
		table:     make(map[[2]uint64]mstore.GroupTableEntry),
		gcast:     make(map[[2]uint64]mstore.GroupcastGroup),
		prior:     make(map[uint8]fakePrior),
		settings:  make(map[string]string),
	}
}

func (f *fakeStore) GetSetting(_ context.Context, key mstore.SettingKey) (value string, ok bool, err error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	value, ok = f.settings[key.Name()]
	return value, ok, nil
}

func (f *fakeStore) SetSetting(_ context.Context, key mstore.SettingKey, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settings[key.Name()] = value
	return nil
}

func (f *fakeStore) SetSettings(_ context.Context, values map[mstore.SettingKey]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, v := range values {
		f.settings[k.Name()] = v
	}
	return nil
}

func noneIfEmpty(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return append([]byte(nil), b...)
}

// UpdateFabricCredentials keeps the prior values on a committed row and
// marks it pending, as store.Fabrics describes.
func (f *fakeStore) UpdateFabricCredentials(_ context.Context, fabricIndex datatype.FabricIndex, c mstore.FabricCredentials) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.fabrics[fabricIndex]
	if !ok {
		return mstore.ErrFabricNotFound
	}
	id, ok := f.identity[uint8(fabricIndex)]
	if !ok {
		return mstore.ErrIdentityNotFound
	}
	if r.Pending == mstore.FabricCommitted {
		f.prior[uint8(fabricIndex)] = fakePrior{identity: id, fabric: r}
		r.Pending = mstore.FabricPendingUpdate
	}
	id.NOC, id.ICAC, id.PrivateKey = c.NOC, c.ICAC, c.PrivateKey
	r.NodeID = c.NodeID
	f.identity[uint8(fabricIndex)] = id
	f.fabrics[fabricIndex] = r
	return nil
}

func (f *fakeStore) CommitFabric(_ context.Context, fabricIndex datatype.FabricIndex) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.fabrics[fabricIndex]
	if !ok {
		return mstore.ErrFabricNotFound
	}
	r.Pending = mstore.FabricCommitted
	f.fabrics[fabricIndex] = r
	delete(f.prior, uint8(fabricIndex))
	return nil
}

func (f *fakeStore) RollbackFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (mstore.FabricPending, error) {
	f.mu.Lock()
	r, ok := f.fabrics[fabricIndex]
	if !ok {
		f.mu.Unlock()
		return mstore.FabricCommitted, mstore.ErrFabricNotFound
	}
	if r.Pending != mstore.FabricCommitted {
		f.owedID++
		f.owed = append(f.owed, mstore.OwedFabricEvent{ID: f.owedID, Kind: r.Pending, Fabric: r})
	}
	switch r.Pending {
	case mstore.FabricCommitted:
	case mstore.FabricPendingAdd:
		delete(f.acls, uint8(fabricIndex))
		for k := range f.table {
			if k[0] == uint64(fabricIndex) {
				delete(f.table, k)
			}
		}
		f.mu.Unlock()
		return mstore.FabricPendingAdd, f.RemoveFabric(ctx, fabricIndex)
	case mstore.FabricPendingUpdate:
		p := f.prior[uint8(fabricIndex)]
		delete(f.prior, uint8(fabricIndex))
		f.identity[uint8(fabricIndex)] = p.identity
		r.NodeID, r.VendorID = p.fabric.NodeID, p.fabric.VendorID
		r.VIDVerificationStatement, r.VVSC = p.fabric.VIDVerificationStatement, p.fabric.VVSC
		was := r.Pending
		r.Pending = mstore.FabricCommitted
		f.fabrics[fabricIndex] = r
		f.mu.Unlock()
		return was, nil
	}
	f.mu.Unlock()
	return r.Pending, nil
}

func (f *fakeStore) ListGroupcastGroups(_ context.Context, fabricIndex datatype.FabricIndex) ([]mstore.GroupcastGroup, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	var out []mstore.GroupcastGroup
	for k, v := range f.gcast {
		if k[0] == uint64(fabricIndex) {
			out = append(out, v)
		}
	}
	return out, nil
}

func (f *fakeStore) UpsertGroupcastGroup(_ context.Context, g mstore.GroupcastGroup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gcast[[2]uint64{uint64(g.FabricIndex), uint64(g.GroupID)}] = g
	return nil
}

func (f *fakeStore) RemoveGroupcastGroup(_ context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.gcast, [2]uint64{uint64(fabricIndex), uint64(groupID)})
	return nil
}

func (f *fakeStore) RemoveGroup(ctx context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) error {
	return errors.Join(f.RemoveGroupTableEntry(ctx, fabricIndex, groupID), f.RemoveGroupcastGroup(ctx, fabricIndex, groupID))
}

// ListFabrics lists the fabrics by ascending index, as the SQLite store does.
func (f *fakeStore) ListFabrics(_ context.Context) ([]mstore.FabricRecord, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]mstore.FabricRecord, 0, len(f.fabrics))
	for idx := range f.fabrics {
		out = append(out, f.fabrics[idx])
	}
	slices.SortFunc(out, func(a, b mstore.FabricRecord) int { return cmp.Compare(a.FabricIndex, b.FabricIndex) })
	return out, nil
}

func (f *fakeStore) GetFabric(_ context.Context, fabricIndex datatype.FabricIndex) (mstore.FabricRecord, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	r, ok := f.fabrics[fabricIndex]
	if !ok {
		return mstore.FabricRecord{}, mstore.ErrFabricNotFound
	}
	return r, nil
}

func (f *fakeStore) AddFabric(_ context.Context, rec mstore.FabricRecord, _ ...datatype.FabricIndex) (datatype.FabricIndex, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	idx := f.nextIdx
	f.nextIdx++
	rec.FabricIndex = datatype.FabricIndex(idx)
	f.fabrics[datatype.FabricIndex(idx)] = rec
	return datatype.FabricIndex(idx), nil
}

func (f *fakeStore) UpdateFabricLabel(_ context.Context, fabricIndex datatype.FabricIndex, label string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.fabrics[fabricIndex]
	if !ok {
		return mstore.ErrFabricNotFound
	}
	r.Label = label
	f.fabrics[fabricIndex] = r
	return nil
}

func (f *fakeStore) UpdateFabricNodeID(_ context.Context, fabricIndex datatype.FabricIndex, nodeID datatype.NodeID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.fabrics[fabricIndex]
	if !ok {
		return mstore.ErrFabricNotFound
	}
	r.NodeID = nodeID
	f.fabrics[fabricIndex] = r
	return nil
}

func (f *fakeStore) RemoveFabric(_ context.Context, fabricIndex datatype.FabricIndex) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.fabrics[fabricIndex]; !ok {
		return mstore.ErrFabricNotFound
	}
	delete(f.fabrics, fabricIndex)
	delete(f.identity, uint8(fabricIndex))
	// Mirror FK CASCADE: remove all group keys for this fabric.
	for k := range f.groupKeys {
		if k[0] == uint64(fabricIndex) {
			delete(f.groupKeys, k)
		}
	}
	for k := range f.groupMaps {
		if k[0] == uint64(fabricIndex) {
			delete(f.groupMaps, k)
		}
	}
	for k := range f.gcast {
		if k[0] == uint64(fabricIndex) {
			delete(f.gcast, k)
		}
	}
	return nil
}

func (f *fakeStore) UpsertIdentity(_ context.Context, rec mstore.IdentityRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.identity[uint8(rec.FabricIndex)] = rec
	return nil
}

func (f *fakeStore) GetIdentity(_ context.Context, fabricIndex datatype.FabricIndex) (mstore.IdentityRecord, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	r, ok := f.identity[uint8(fabricIndex)]
	if !ok {
		return mstore.IdentityRecord{}, mstore.ErrIdentityNotFound
	}
	return r, nil
}

// ReplaceACL is the AddNOC default-entry insertion path. Entries are
// kept so a test can assert on what AddNOC actually persisted.
func (f *fakeStore) ReplaceACL(_ context.Context, fabricIndex datatype.FabricIndex, entries []mstore.ACLEntry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(entries) == 0 {
		delete(f.acls, uint8(fabricIndex))
		return nil
	}
	f.acls[uint8(fabricIndex)] = append([]mstore.ACLEntry(nil), entries...)
	return nil
}

// ListACL returns the entries persisted for fabricIndex.
func (f *fakeStore) ListACL(_ context.Context, fabricIndex datatype.FabricIndex) ([]mstore.ACLEntry, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return append([]mstore.ACLEntry(nil), f.acls[uint8(fabricIndex)]...), nil
}

// GroupStoreFacade methods.
func gksKey(fabricIndex datatype.FabricIndex, groupKeySetID uint16) [2]uint64 {
	return [2]uint64{uint64(fabricIndex), uint64(groupKeySetID)}
}

func gmKey(fabricIndex datatype.FabricIndex, groupID datatype.GroupID) [2]uint64 {
	return [2]uint64{uint64(fabricIndex), uint64(groupID)}
}

func (f *fakeStore) UpsertGroupKeySet(_ context.Context, rec mstore.GroupKeySet) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groupKeys[gksKey(rec.FabricIndex, rec.GroupKeySetID)] = rec
	return nil
}

func (f *fakeStore) GetGroupKeySet(_ context.Context, fabricIndex datatype.FabricIndex, groupKeySetID uint16) (mstore.GroupKeySet, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	r, ok := f.groupKeys[gksKey(fabricIndex, groupKeySetID)]
	if !ok {
		return mstore.GroupKeySet{}, mstore.ErrGroupKeySetNotFound
	}
	return r, nil
}

func (f *fakeStore) ListGroupKeySets(_ context.Context, fabricIndex datatype.FabricIndex) ([]mstore.GroupKeySet, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	var out []mstore.GroupKeySet
	for k, v := range f.groupKeys {
		if k[0] == uint64(fabricIndex) {
			out = append(out, v)
		}
	}
	return out, nil
}

func (f *fakeStore) RemoveGroupKeySet(_ context.Context, fabricIndex datatype.FabricIndex, groupKeySetID uint16) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.groupKeys, gksKey(fabricIndex, groupKeySetID))
	// Mirror store.RemoveGroupKeySet: the fabric's GroupKeyMap entries
	// naming the removed set go with it.
	for k, m := range f.groupMaps {
		if k[0] == uint64(fabricIndex) && m.GroupKeySetID == groupKeySetID {
			delete(f.groupMaps, k)
		}
	}
	return nil
}

// OwedFabricEvents and AckOwedFabricEvent hold the events RollbackFabric
// records, as store.Fabrics describes.
func (f *fakeStore) OwedFabricEvents(context.Context) ([]mstore.OwedFabricEvent, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return slices.Clone(f.owed), nil
}

func (f *fakeStore) AckOwedFabricEvent(_ context.Context, id uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.owed = slices.DeleteFunc(f.owed, func(ev mstore.OwedFabricEvent) bool { return ev.ID == id })
	return nil
}

// UpdateFabricVendorVerification writes both parts under the one lock.
func (f *fakeStore) UpdateFabricVendorVerification(_ context.Context, fabricIndex datatype.FabricIndex, u mstore.FabricVendorUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.fabrics[fabricIndex]
	if !ok {
		return mstore.ErrFabricNotFound
	}
	if u.VendorID != nil {
		r.VendorID = *u.VendorID
	}
	if u.SetVIDData {
		r.VIDVerificationStatement, r.VVSC = noneIfEmpty(u.Statement), noneIfEmpty(u.VVSC)
	}
	f.fabrics[fabricIndex] = r
	return nil
}

// ReplaceGroupKeyMappings swaps the fabric's map under the one lock.
func (f *fakeStore) ReplaceGroupKeyMappings(_ context.Context, fabricIndex datatype.FabricIndex, mappings []mstore.GroupKeyMapping) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.groupMaps {
		if k[0] == uint64(fabricIndex) {
			delete(f.groupMaps, k)
		}
	}
	for _, m := range mappings {
		m.FabricIndex = fabricIndex
		f.groupMaps[gmKey(fabricIndex, m.GroupID)] = m
		f.gmNext++
		f.gmSeq[gmKey(fabricIndex, m.GroupID)] = f.gmNext
	}
	return nil
}

func (f *fakeStore) SetGroupKeyMapping(_ context.Context, m mstore.GroupKeyMapping) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.groupMaps[gmKey(m.FabricIndex, m.GroupID)]; !ok {
		f.gmNext++
		f.gmSeq[gmKey(m.FabricIndex, m.GroupID)] = f.gmNext
	}
	f.groupMaps[gmKey(m.FabricIndex, m.GroupID)] = m
	return nil
}

func (f *fakeStore) RemoveGroupKeyMapping(_ context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.groupMaps, gmKey(fabricIndex, groupID))
	return nil
}

func (f *fakeStore) ListGroupKeyMappings(_ context.Context, fabricIndex datatype.FabricIndex) ([]mstore.GroupKeyMapping, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	var out []mstore.GroupKeyMapping
	for k, v := range f.groupMaps {
		if k[0] == uint64(fabricIndex) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b mstore.GroupKeyMapping) int {
		return cmp.Compare(f.gmSeq[gmKey(fabricIndex, a.GroupID)], f.gmSeq[gmKey(fabricIndex, b.GroupID)])
	})
	return out, nil
}

func (f *fakeStore) UpsertGroupTableEntry(_ context.Context, e mstore.GroupTableEntry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	e.Endpoints = append([]datatype.EndpointNumber(nil), e.Endpoints...)
	f.table[gmKey(e.FabricIndex, e.GroupID)] = e
	return nil
}

func (f *fakeStore) RemoveGroupTableEntry(_ context.Context, fabricIndex datatype.FabricIndex, groupID datatype.GroupID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.table, gmKey(fabricIndex, groupID))
	return nil
}

func (f *fakeStore) ListGroupTable(_ context.Context, fabricIndex datatype.FabricIndex) ([]mstore.GroupTableEntry, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	var out []mstore.GroupTableEntry
	for k, v := range f.table {
		if k[0] == uint64(fabricIndex) {
			out = append(out, v)
		}
	}
	return out, nil
}

// ---- TLV cert helpers (reused from verify_test conventions) ----

const (
	testSigAlgoECDSA    uint64 = 1
	testPubAlgoEC       uint64 = 1
	testCurvePrime256v1 uint64 = 1

	// testDefaultFabricID / testDefaultNodeID are the subject identity
	// [buildCoreTestTBSForSubject] / [buildCoreSignedCert] stamp when a caller does
	// not need to control them explicitly. Kept as named constants (rather
	// than repeating the hex literal) so tests that must keep the same
	// FabricID stable across an AddNOC → UpdateNOC pair — while varying
	// NodeID — reference one source of truth.
	testDefaultFabricID datatype.FabricID = 0xBBBB
	testDefaultNodeID   datatype.NodeID   = 0xAAAA
)

func marshalTestPub(priv *ecdsa.PrivateKey) []byte {
	return elliptic.Marshal(elliptic.P256(), priv.PublicKey.X, priv.PublicKey.Y) //nolint:staticcheck // SA1019: canonical raw-point encoding for Matter TLV test fixtures
}

// buildCoreTestTBSForSubject builds the TLV to-be-signed cert body,
// stamping the caller-supplied fabricID/nodeID into the NOC subject.
// isRoot==true ignores both (root certs carry an RCAC-ID subject, not
// a FabricID/NodeID pair).
func buildCoreTestTBSForSubject(t *testing.T, pub []byte, isRoot bool, fabricID datatype.FabricID, nodeID datatype.NodeID) []byte {
	t.Helper()
	e := tlv.NewEncoder()
	e.StartStruct(tlv.AnonymousTag())
	e.PutOctets(tlv.ContextTag(1), []byte{0x01})   // serial
	e.PutUint(tlv.ContextTag(2), testSigAlgoECDSA) // sig algo

	// Issuer
	e.StartList(tlv.ContextTag(3))
	e.PutUint(tlv.ContextTag(20), uint64(0x0001)) // RCAC-ID
	if err := e.EndContainer(); err != nil {
		t.Fatalf("EndContainer issuer: %v", err)
	}

	e.PutUint(tlv.ContextTag(4), uint64(1000)) // NotBefore
	e.PutUint(tlv.ContextTag(5), uint64(0))    // NotAfter (never)

	// Subject
	e.StartList(tlv.ContextTag(6))
	if isRoot {
		e.PutUint(tlv.ContextTag(20), uint64(0x0001)) // RCAC-ID → IsRoot()
	} else {
		// NOC: NodeID (tag 17) + FabricID (tag 21)
		e.PutUint(tlv.ContextTag(17), uint64(nodeID))
		e.PutUint(tlv.ContextTag(21), uint64(fabricID))
	}
	if err := e.EndContainer(); err != nil {
		t.Fatalf("EndContainer subject: %v", err)
	}

	e.PutUint(tlv.ContextTag(7), testPubAlgoEC)       // pub algo
	e.PutUint(tlv.ContextTag(8), testCurvePrime256v1) // curve
	e.PutOctets(tlv.ContextTag(9), pub)               // public key

	putCoreTestExtensions(t, e, isRoot)

	if err := e.EndContainer(); err != nil {
		t.Fatalf("EndContainer top: %v", err)
	}
	raw, err := e.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}
	return raw
}

// putCoreTestExtensions writes tag 10 in the shape a real operational
// certificate carries (matter.js CertificateAuthority.ts): the RCAC is a CA
// with keyCertSign|cRLSign; the NOC is not a CA, has keyUsage
// digitalSignature, EKU serverAuth+clientAuth and a 20-byte SKID — the
// predicates mattercert.Verifier.Verify enforces on AddNOC. Both
// cert builders in this file use it so the signed TBS and the re-emitted
// certificate carry identical bytes.
func putCoreTestExtensions(t *testing.T, e *tlv.Encoder, isRoot bool) {
	t.Helper()
	e.StartList(tlv.ContextTag(10))
	e.StartStruct(tlv.ContextTag(1))
	e.PutBool(tlv.ContextTag(1), isRoot) // isCA
	if isRoot {
		e.PutUint(tlv.ContextTag(2), 1) // pathLen = 1
	}
	if err := e.EndContainer(); err != nil {
		t.Fatalf("EndContainer basicConstraints: %v", err)
	}
	if isRoot {
		// KeyUsage (extTag=2): keyCertSign (bit 5 = 0x20) | cRLSign (bit 6 = 0x40).
		e.PutUint(tlv.ContextTag(2), uint64(0x60))
	} else {
		e.PutUint(tlv.ContextTag(2), uint64(0x01)) // digitalSignature
		e.StartArray(tlv.ContextTag(3))            // EKU: serverAuth, clientAuth
		e.PutUint(tlv.AnonymousTag(), 1)
		e.PutUint(tlv.AnonymousTag(), 2)
		if err := e.EndContainer(); err != nil {
			t.Fatalf("EndContainer eku: %v", err)
		}
	}
	e.PutOctets(tlv.ContextTag(4), bytes.Repeat([]byte{0x5A}, 20)) // SKID
	// AKID: the issuer's SKID — every fixture key identifier is the same.
	// matter.js requires the authorityKeyIdentifier on a NOC (Noc.ts:166-169).
	e.PutOctets(tlv.ContextTag(5), bytes.Repeat([]byte{0x5A}, 20))
	if err := e.EndContainer(); err != nil {
		t.Fatalf("EndContainer ext: %v", err)
	}
}

func buildCoreSignedCert(t *testing.T, priv *ecdsa.PrivateKey, isRoot bool, signerPriv *ecdsa.PrivateKey) []byte {
	t.Helper()
	return buildCoreSignedCertForSubject(t, marshalTestPub(priv), isRoot, signerPriv, testDefaultFabricID, testDefaultNodeID)
}

// buildCoreSignedCertForPubKey mints a certificate over pub — a raw
// 65-byte uncompressed EC-P256 point — rather than deriving the point
// from a private key the test holds. Real commissioners work this way:
// the CSRResponse's embedded PKCS#10 request carries the device's own
// pending public key (see [extractPendingCSRPubKey]), and the CA signs
// a certificate over THAT key, never a throwaway key of its own. A NOC
// minted over any other key fails go-fabric's
// AddNOC/UpdateNOC "public key must match the pending CSR" check —
// which is the correct rejection path for tests that intentionally
// exercise it (see [buildTestNOCAndRoot]), but the wrong fixture for
// tests that need a NOC that actually installs.
//
// fabricID/nodeID let the caller pin the subject identity explicitly,
// which UpdateNOC-flow tests need to hold FabricID stable across
// AddNOC → UpdateNOC while varying NodeID (UpdateNOC permits a NodeID
// change but rejects a FabricID change per Matter §11.18.6.9).
func buildCoreSignedCertForPubKey(t *testing.T, pub []byte, isRoot bool, signerPriv *ecdsa.PrivateKey, fabricID datatype.FabricID, nodeID datatype.NodeID) []byte {
	t.Helper()
	return buildCoreSignedCertForSubject(t, pub, isRoot, signerPriv, fabricID, nodeID)
}

// buildCoreSignedCertForSubject is the shared implementation behind
// [buildCoreSignedCert] and [buildCoreSignedCertForPubKey].
func buildCoreSignedCertForSubject(t *testing.T, pub []byte, isRoot bool, signerPriv *ecdsa.PrivateKey, fabricID datatype.FabricID, nodeID datatype.NodeID) []byte {
	t.Helper()
	tbs := buildCoreTestTBSForSubject(t, pub, isRoot, fabricID, nodeID)

	// Build a probe cert with a zero-placeholder signature so Decode
	// succeeds; then derive the DER TBS bytes and sign over those.
	// This matches the verification path in mattercert.Verifier which
	// hashes TBSToDER(cert) — not the raw TLV bytes.
	if len(tbs) == 0 || tbs[len(tbs)-1] != 0x18 {
		t.Fatalf("buildCoreTestTBSForSubject: trailing byte not End-of-Container, got %#x", tbs[len(tbs)-1])
	}
	probeRaw := append([]byte(nil), tbs[:len(tbs)-1]...)
	probeRaw = append(probeRaw, 0x30, 11, 0x40)
	probeRaw = append(probeRaw, make([]byte, 64)...)
	probeRaw = append(probeRaw, 0x18)
	probeCert, err := mattercert.Decode(probeRaw)
	if err != nil {
		t.Fatalf("decode probe cert: %v", err)
	}
	tbsDER, err := mattercert.TBSToDER(probeCert)
	if err != nil {
		t.Fatalf("TBSToDER: %v", err)
	}

	hash := sha256.Sum256(tbsDER)
	r, s, serr := ecdsa.Sign(rand.Reader, signerPriv, hash[:])
	if serr != nil {
		t.Fatalf("ecdsa.Sign: %v", serr)
	}
	sig := make([]byte, 64)
	rb, sb := r.Bytes(), s.Bytes()
	copy(sig[32-len(rb):32], rb)
	copy(sig[64-len(sb):64], sb)

	// Re-encode with signature.
	e := tlv.NewEncoder()
	e.StartStruct(tlv.AnonymousTag())
	e.PutOctets(tlv.ContextTag(1), []byte{0x01})
	e.PutUint(tlv.ContextTag(2), testSigAlgoECDSA)

	e.StartList(tlv.ContextTag(3))
	e.PutUint(tlv.ContextTag(20), uint64(0x0001))
	if err := e.EndContainer(); err != nil {
		t.Fatalf("EndContainer issuer2: %v", err)
	}

	e.PutUint(tlv.ContextTag(4), uint64(1000))
	e.PutUint(tlv.ContextTag(5), uint64(0))

	e.StartList(tlv.ContextTag(6))
	if isRoot {
		e.PutUint(tlv.ContextTag(20), uint64(0x0001))
	} else {
		e.PutUint(tlv.ContextTag(17), uint64(nodeID))
		e.PutUint(tlv.ContextTag(21), uint64(fabricID))
	}
	if err := e.EndContainer(); err != nil {
		t.Fatalf("EndContainer subject2: %v", err)
	}

	e.PutUint(tlv.ContextTag(7), testPubAlgoEC)
	e.PutUint(tlv.ContextTag(8), testCurvePrime256v1)
	e.PutOctets(tlv.ContextTag(9), pub)

	putCoreTestExtensions(t, e, isRoot)

	e.PutOctets(tlv.ContextTag(11), sig)

	if err := e.EndContainer(); err != nil {
		t.Fatalf("EndContainer top2: %v", err)
	}
	raw, err := e.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}
	return raw
}

// buildTestNOCAndRoot returns rootRaw, nocRaw, rootPriv for AddNOC tests.
//
// nocRaw is minted over a throwaway key that is NOT the pending CSR
// key any CSRRequest call would install — it is a validly-signed NOC
// chained to rootRaw, but its embedded public key never matches
// whatever AddNOC/UpdateNOC currently holds as the pending key. That
// makes this fixture correct for exactly one purpose: exercising the
// NodeOperationalCertStatusInvalidPublicKey rejection path (chip
// FabricTable.cpp:890 / matter.js Fabric.ts:623-625 at 2fc8945be). Tests that need
// a NOC that actually installs must mint over the cluster's real
// pending key instead — see [commissionTestFabric],
// [issueCSRPendingPubKey], and [buildCoreSignedCertForPubKey].
func buildTestNOCAndRoot(t *testing.T) (
	rootRaw []byte,
	nocRaw []byte,
	rootPriv *ecdsa.PrivateKey,
) {
	t.Helper()

	var err error

	rootPriv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey root: %v", err)
	}

	nocPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey noc: %v", err)
	}

	rootRaw = buildCoreSignedCert(t, rootPriv, true, rootPriv)
	nocRaw = buildCoreSignedCert(t, nocPriv, false, rootPriv)

	return rootRaw, nocRaw, rootPriv
}

// extractPendingCSRPubKey decodes a CSRResponse.NOCSRElements payload
// (Matter §11.18.4.8: an anonymous Structure with context tag 1 = DER
// PKCS#10 CSR, tag 2 = the echoed nonce), parses the CSR, and returns
// the embedded ECDSA public key both as the raw uncompressed EC-P256
// point (65 bytes, 0x04-prefixed — the shape [buildCoreSignedCertForPubKey]
// expects) and in typed form. This is the public key a real
// commissioner signs the follow-up NOC over.
func extractPendingCSRPubKey(t *testing.T, nocsrElements []byte) (raw []byte, pub *ecdsa.PublicKey) {
	t.Helper()

	dec := tlv.NewDecoder(nocsrElements)
	outer, err := dec.Next()
	if err != nil {
		t.Fatalf("NOCSRElements: decode outer element: %v", err)
	}
	if outer.Type != tlv.TypeStructure {
		t.Fatalf("NOCSRElements: outer element type = %v, want Structure", outer.Type)
	}

	var csrDER []byte
	for {
		el, err := dec.Next()
		if err != nil {
			t.Fatalf("NOCSRElements: decode field: %v", err)
		}
		if el.IsEndContainer {
			break
		}
		if el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == 1 {
			csrDER = el.Octets
		}
	}
	if len(csrDER) == 0 {
		t.Fatal("NOCSRElements: CSR (context tag 1) missing or empty")
	}

	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		t.Fatalf("ParseCertificateRequest: %v", err)
	}
	ecdsaPub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("CSR public key type = %T, want *ecdsa.PublicKey", csr.PublicKey)
	}
	raw = elliptic.Marshal(elliptic.P256(), ecdsaPub.X, ecdsaPub.Y) //nolint:staticcheck // SA1019: canonical raw-point encoding matches the NOC subject public-key wire field
	return raw, ecdsaPub
}

// sessionChallengeCtx names a session attestation challenge on ctx unless
// the caller stamped its own: AttestationRequest, CSRRequest and
// SignVIDVerificationRequest sign over the challenge of the session the
// invoke arrived on and refuse a request that carries none (the bridge
// stamps it, [core.WithInvokeAttestationChallenge]).
//
// The challenge is a session's: a ctx whose subject is not a peer is
// sent over PASE ([overPASE]).
func sessionChallengeCtx(ctx context.Context) context.Context {
	ctx = overPASE(ctx)
	if core.InvokeAttestationChallengeFromContext(ctx) != nil {
		return ctx
	}
	return core.WithInvokeAttestationChallenge(ctx, bytes.Repeat([]byte{0xA5}, 16))
}

// overPASE is ctx as a commissioner's PASE session sends it: a ctx whose
// subject is not a peer gets a PASE subject (no fabric yet), a peer's
// subject stays. The fail-safe commands count only a PASE subject as the
// session without a fabric (core.FailSafeArmedFor); a test that
// commissions from context.Background() or the node's own subject states
// the session here.
func overPASE(ctx context.Context) context.Context {
	if contract.SubjectOf(ctx).IsPeer() {
		return ctx
	}
	return contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModePASE})
}

// issueCSRPendingPubKey invokes CSRRequest (opcode 0x04) against oc and
// returns the raw 65-byte EC-P256 public key from the returned
// CSRResponse — the key a real commissioner would sign the follow-up
// NOC over. forUpdate is [opcredsdef.CsrRequestRequest.IsForUpdateNoc];
// callers issuing an UpdateNOC-bound CSR pass a ctx that already carries
// the fabric's CASE subject ([contract.WithSubject]).
func issueCSRPendingPubKey(ctx context.Context, t *testing.T, oc *core.OperationalCredentials, forUpdate bool) []byte {
	t.Helper()

	resp, err := oc.MatterInvoke(sessionChallengeCtx(ctx), 0x04, opcredsdef.CsrRequestRequest{
		CsrNonce:       make([]byte, 32),
		IsForUpdateNoc: new(forUpdate),
	})
	if err != nil {
		t.Fatalf("CSRRequest(IsForUpdateNOC=%v): %v", forUpdate, err)
	}
	csrResp, ok := resp.(opcredsdef.CsrResponse)
	if !ok {
		t.Fatalf("CSRRequest response type = %T, want opcredsdef.CsrResponse", resp)
	}
	raw, _ := extractPendingCSRPubKey(t, csrResp.NocsrElements)
	return raw
}

// commissionTestFabric drives the real commissioning sequence —
// AddTrustedRootCertificate → CSRRequest → AddNOC with a NOC minted
// over the CSR's actual pending public key — against oc, and returns
// the trust root (raw Matter Certificate TLV bytes + private key) plus
// the FabricIndex AddNOC installed. Fails the test immediately if
// AddNOC does not return NodeOperationalCertStatusOk, so callers can treat the return
// values as a successfully committed fabric.
func commissionTestFabric(ctx context.Context, t *testing.T, oc *core.OperationalCredentials) (rootRaw []byte, rootPriv *ecdsa.PrivateKey, fabricIndex datatype.FabricIndex) {
	t.Helper()
	ctx = overPASE(ctx)

	var err error
	rootPriv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey root: %v", err)
	}
	rootRaw = buildCoreSignedCert(t, rootPriv, true, rootPriv)

	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: rootRaw,
	}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}

	pendingPub := issueCSRPendingPubKey(ctx, t, oc, false)
	nocRaw := buildCoreSignedCertForPubKey(t, pendingPub, false, rootPriv, testDefaultFabricID, testDefaultNodeID)

	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue:         nocRaw,
		IpkValue:         make([]byte, 16),
		CaseAdminSubject: 0xABCD,
		AdminVendorId:    0x1234,
	})
	if err != nil {
		t.Fatalf("AddNOC: %v", err)
	}
	nr, ok := nocAnswerOf(resp)
	if !ok {
		t.Fatalf("AddNOC response type = %T, want core.NOCResponse", resp)
	}
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("AddNOC StatusCode = %d (%s), want OK", nr.StatusCode, nr.DebugText)
	}
	return rootRaw, rootPriv, nr.FabricIndex
}

// mintUpdateNOC issues an IsForUpdateNOC CSR against fabCtx (a context
// already carrying the CASE subject of fabricIndex — see
// [contract.WithSubject]) and mints a NOC over the resulting pending
// key, signed by signerPriv and stamped with fabricID/nodeID. Returns
// the raw NOC bytes ready for an UpdateNOC (0x07) invoke on the same
// fabCtx. Used by UpdateNOC behaviour tests that need to vary the
// signer / FabricID / NodeID independently while still minting over
// the cluster's real pending key.
func mintUpdateNOC(fabCtx context.Context, t *testing.T, oc *core.OperationalCredentials, signerPriv *ecdsa.PrivateKey, fabricID datatype.FabricID, nodeID datatype.NodeID) []byte {
	t.Helper()

	// A real UpdateNOC runs in a fresh FailSafe window: the commissioner
	// re-arms ArmFailSafe (→ ClearPendingState) before the update CSRRequest.
	// Without that reset, the CSRRequest lands in the same window as the
	// initial AddNOC and is rejected with ConstraintError — matter.js
	// OperationalCredentialsServer.ts:132-138 (failsafeContext.fabricIndex !==
	// undefined). Simulate the re-arm here so the helper reflects the real flow:
	// the new window is armed by the fabric that updates its NOC.
	updating := contract.SubjectOf(fabCtx).Fabric
	commitForTest(t, oc)
	oc.ReplaceFailSafeForTest(armedFailSafe(updating))
	oc.ClearPendingState()
	pendingPub := issueCSRPendingPubKey(fabCtx, t, oc, true)
	return buildCoreSignedCertForPubKey(t, pendingPub, false, signerPriv, fabricID, nodeID)
}

// commitForTest is CommissioningComplete's durable commit
// (OperationalCredentials.CommitFailSafe) as GeneralCommissioning runs it;
// it fails the test when the commit fails.
func commitForTest(t *testing.T, oc *core.OperationalCredentials) {
	t.Helper()
	ctx := context.Background()
	oc.CommitFailSafe(ctx, func(commit func(context.Context) error) {
		if err := commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	})
}

// nocResult is a NOCResponse as the tests compare it: an absent fabric is 0,
// an absent text "".
type nocResult struct {
	StatusCode  opcredsdef.NodeOperationalCertStatusEnum
	FabricIndex datatype.FabricIndex
	DebugText   string
}

// nocAnswerOf reads a command's response as a NOCResponse.
func nocAnswerOf(resp any) (nocResult, bool) {
	r, ok := resp.(opcredsdef.NocResponse)
	if !ok {
		return nocResult{}, false
	}
	out := nocResult{StatusCode: r.StatusCode}
	if r.FabricIndex != nil {
		out.FabricIndex = *r.FabricIndex
	}
	if r.DebugText != nil {
		out.DebugText = *r.DebugText
	}
	return out, true
}

// nocAnswer is nocAnswerOf for a response that is one.
func nocAnswer(resp any) nocResult {
	r, ok := nocAnswerOf(resp)
	if !ok {
		panic(fmt.Sprintf("the command answered %T, no NOCResponse", resp))
	}
	return r
}

// octetsOf is an optional octet string, nil when absent.
func octetsOf(p *[]byte) []byte {
	if p == nil {
		return nil
	}
	return *p
}
