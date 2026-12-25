// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

// Parity tests for fabric store operations against connectedhomeip's FabricTable.
//
// A port of connectedhomeip src/credentials/tests/TestFabricTable.cpp at 043d5633,
// selected cases by meaning.
//
// go-fabric mapping:
//   chip::FabricTable maps to [Store] + its AddFabric / RemoveFabric /
//   UpdateFabricLabel / ListFabrics / GetFabric surface.
//   chip::FabricIndex (1..254) maps to [FabricRecord.FabricIndex].
//   chip::kUndefinedFabricIndex (0) maps to FabricIndex == 0 triggering
//   auto-allocation in [Store.AddFabric].
//
//   The store keeps certificates as raw blobs and validates no chain; that
//   is the OperationalCredentials cluster's responsibility.

package store_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// ─── TestFabricLookup ─────────────────────────────────────────────────────────

// TestParityChip_FabricLookup_ByExplicitIndex verifies that GetFabric finds
// each of two fabrics by its fabric_index, and that index 0 is never a valid
// lookup key (kUndefinedFabricIndex in chip).
//
// The index-0 case is the one of chip
// src/credentials/tests/TestFabricTable.cpp:2537-2573 at 043d5633 (TEST_F
// "TestFabricLookup"); chip finds its two fabrics by root public key and
// fabric id, not by index.
func TestParityChip_FabricLookup_ByExplicitIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := store.New(openTestDB(t))

	// Insert two fabrics with distinct roots (different seeds).
	idx1, err := s.AddFabric(ctx, newFabricRecord(0, 1))
	if err != nil {
		t.Fatalf("AddFabric 1: %v", err)
	}
	idx2, err := s.AddFabric(ctx, newFabricRecord(0, 2))
	if err != nil {
		t.Fatalf("AddFabric 2: %v", err)
	}

	// Lookup by index 1 must succeed and return the record of that index.
	got1, err := s.GetFabric(ctx, idx1)
	if err != nil {
		t.Fatalf("GetFabric(idx1): %v", err)
	}
	if got1.FabricIndex != idx1 {
		t.Errorf("FabricIndex=%d want %d", got1.FabricIndex, idx1)
	}

	// Lookup by index 2 must succeed and return the record of that index.
	got2, err := s.GetFabric(ctx, idx2)
	if err != nil {
		t.Fatalf("GetFabric(idx2): %v", err)
	}
	if got2.FabricIndex != idx2 {
		t.Errorf("FabricIndex=%d want %d", got2.FabricIndex, idx2)
	}

	// Lookup at index 0 (kUndefinedFabricIndex) must fail.
	if _, err := s.GetFabric(ctx, 0); !errors.Is(err, store.ErrFabricNotFound) {
		t.Errorf("GetFabric(0): got %v, want ErrFabricNotFound", err)
	}
}

// ─── ShouldFailSetFabricIndexWithInvalidIndex ────────────────────────────────

// TestParityChip_AddFabric_IndexZeroAutoAssigns verifies that passing
// FabricIndex==0 to AddFabric triggers auto-allocation: 0 is the caller's
// signal for "assign me the next free slot".
//
// chip has no such signal: SetFabricIndexForNextAddition refuses
// kUndefinedFabricIndex with CHIP_ERROR_INVALID_FABRIC_INDEX
// (src/credentials/tests/TestFabricTable.cpp:2575-2583 at 043d5633, TEST_F
// "ShouldFailSetFabricIndexWithInvalidIndex").
func TestParityChip_AddFabric_IndexZeroAutoAssigns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := store.New(openTestDB(t))

	idx, err := s.AddFabric(ctx, newFabricRecord(0, 5))
	if err != nil {
		t.Fatalf("AddFabric with index 0: %v", err)
	}
	if idx == 0 {
		t.Errorf("auto-assigned index must be >= 1, got 0")
	}
}

// ─── ShouldAddFabricAtRequestedIndex ─────────────────────────────────────────

// TestParityChip_AddFabric_AtRequestedIndex verifies that when an explicit
// non-zero FabricIndex is supplied the record is stored at exactly that slot.
//
// Mirrors chip src/credentials/tests/TestFabricTable.cpp:2608
// (TEST_F "ShouldAddFabricAtRequestedIndex").
func TestParityChip_AddFabric_AtRequestedIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := store.New(openTestDB(t))

	// Insert at index 2, then at index 1 (out of order, as chip test does).
	rec2 := newFabricRecord(2, 10)
	if _, err := s.AddFabric(ctx, rec2); err != nil {
		t.Fatalf("AddFabric at 2: %v", err)
	}
	rec1 := newFabricRecord(1, 11)
	if _, err := s.AddFabric(ctx, rec1); err != nil {
		t.Fatalf("AddFabric at 1: %v", err)
	}

	// Verify both are retrievable at their requested indices.
	got1, err := s.GetFabric(ctx, 1)
	if err != nil {
		t.Fatalf("GetFabric(1): %v", err)
	}
	if got1.FabricID != rec1.FabricID {
		t.Errorf("index 1 FabricID=%d want %d", got1.FabricID, rec1.FabricID)
	}

	got2, err := s.GetFabric(ctx, 2)
	if err != nil {
		t.Fatalf("GetFabric(2): %v", err)
	}
	if got2.FabricID != rec2.FabricID {
		t.Errorf("index 2 FabricID=%d want %d", got2.FabricID, rec2.FabricID)
	}
}

// ─── ShouldFailSetFabricIndexWhenInUse ───────────────────────────────────────

// TestParityChip_AddFabric_SameIndexTwiceFails verifies that inserting a
// second fabric at the same explicit index fails (chip CHIP_ERROR_FABRIC_EXISTS).
//
// Mirrors chip src/credentials/tests/TestFabricTable.cpp:2597
// (TEST_F "ShouldFailSetFabricIndexWhenInUse").
func TestParityChip_AddFabric_SameIndexTwiceFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := store.New(openTestDB(t))

	if _, err := s.AddFabric(ctx, newFabricRecord(1, 20)); err != nil {
		t.Fatalf("first AddFabric at 1: %v", err)
	}
	if _, err := s.AddFabric(ctx, newFabricRecord(1, 21)); err == nil {
		t.Fatal("expected error when re-using fabric_index 1, got nil")
	}
}

// ─── TestFabricLabelChange ────────────────────────────────────────────────────

// TestParityChip_FabricLabel_SetAndGet verifies that SetFabricLabel (mapped to
// UpdateFabricLabel) persists the new label and GetFabric returns it.
//
// Mirrors chip src/credentials/tests/TestFabricTable.cpp:2403
// (TEST_F "TestFabricLabelChange") – second scope: label updated correctly.
// The fabric starts without a label, which the test does not read back.
func TestParityChip_FabricLabel_SetAndGet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := store.New(openTestDB(t))

	rec := newFabricRecord(0, 30)
	rec.Label = "" // start unlabelled per chip test
	idx, err := s.AddFabric(ctx, rec)
	if err != nil {
		t.Fatalf("AddFabric: %v", err)
	}

	// Update label to "acme fabric".
	if err := s.UpdateFabricLabel(ctx, idx, "acme fabric"); err != nil {
		t.Fatalf("UpdateFabricLabel: %v", err)
	}

	got, err := s.GetFabric(ctx, idx)
	if err != nil {
		t.Fatalf("GetFabric: %v", err)
	}
	if got.Label != "acme fabric" {
		t.Errorf("Label=%q, want %q", got.Label, "acme fabric")
	}
}

// TestParityChip_FabricLabel_TooLongFails is skipped: the store takes a label
// of any length; the limit of 32 bytes is held by the OperationalCredentials
// cluster handler (handleUpdateFabricLabel). chip's SetFabricLabel returns
// CHIP_ERROR_INVALID_ARGUMENT for a label longer than
// kFabricLabelMaxLengthInBytes (32)
// (src/credentials/tests/TestFabricTable.cpp:2474-2478 at 043d5633, part of
// TEST_F "TestFabricLabelChange").
func TestParityChip_FabricLabel_TooLongFails(t *testing.T) {
	t.Skip("FixMe: go-fabric gap — label-length enforcement is in OperationalCredentials cluster, not store layer")
}

// ─── TestPersistence ─────────────────────────────────────────────────────────

// TestParityChip_Persistence_RoundTrip verifies that FabricID, NodeID,
// VendorID, Label and CompressedID survive a store write/read cycle —
// analogous to chip's TestPersistence, which reads a FabricTable back after
// a restart.
//
// Mirrors chip src/credentials/tests/TestFabricTable.cpp:1494
// (TEST_F "TestPersistence") — key fields verified.
func TestParityChip_Persistence_RoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestDB(t)
	s := store.New(db)

	rec := store.FabricRecord{
		FabricIndex:   0,
		FabricID:      0xFAB000000000001D,
		NodeID:        0x000000000000B00B,
		RootPublicKey: uncompressedP256Fixture(0xAB),
		VendorID:      0xFFF1,
		Label:         "chip-parity-test",
		CompressedID:  [8]byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08},
	}
	idx, err := s.AddFabric(ctx, rec)
	if err != nil {
		t.Fatalf("AddFabric: %v", err)
	}

	// Re-attach to the same DB to simulate a reload.
	s2 := store.New(db)
	got, err := s2.GetFabric(ctx, idx)
	if err != nil {
		t.Fatalf("GetFabric after reload: %v", err)
	}
	if got.FabricID != rec.FabricID {
		t.Errorf("FabricID=%016x want %016x", got.FabricID, rec.FabricID)
	}
	if got.NodeID != rec.NodeID {
		t.Errorf("NodeID=%016x want %016x", got.NodeID, rec.NodeID)
	}
	if got.VendorID != rec.VendorID {
		t.Errorf("VendorID=0x%04X want 0x%04X", got.VendorID, rec.VendorID)
	}
	if got.Label != rec.Label {
		t.Errorf("Label=%q want %q", got.Label, rec.Label)
	}
	if got.CompressedID != rec.CompressedID {
		t.Errorf("CompressedID mismatch")
	}
}

// ─── DeleteFabricCallsDelegate ────────────────────────────────────────────────

// TestParityChip_DeleteFabricCallsDelegate verifies that RemoveFabric removes
// a stored fabric, which is then no longer retrievable. chip's case of that
// name (src/credentials/tests/TestFabricTable.cpp:3213-3254 at 043d5633)
// deletes a fabric that was never committed and checks the delegate's
// callbacks; the store has no callback, the cluster's OnFabricRemoved hook is
// tested in cluster/core.
func TestParityChip_DeleteFabricCallsDelegate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := store.New(openTestDB(t))

	idx, err := s.AddFabric(ctx, newFabricRecord(0, 70))
	if err != nil {
		t.Fatalf("AddFabric: %v", err)
	}

	if err := s.RemoveFabric(ctx, idx); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}

	// Post-delete: fabric must be gone.
	if _, err := s.GetFabric(ctx, idx); !errors.Is(err, store.ErrFabricNotFound) {
		t.Errorf("after delete: got %v, want ErrFabricNotFound", err)
	}
}

// TestParityChip_DeleteNonExistentFabric verifies that attempting to delete a
// non-existent fabric returns an appropriate error (chip returns
// CHIP_ERROR_NOT_FOUND).
//
// Mirrors chip src/credentials/tests/TestFabricTable.cpp:3249 at 043d5633
// (TEST_F "DeleteFabricCallsDelegate" — Delete on uncommitted fabric).
func TestParityChip_DeleteNonExistentFabric(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := store.New(openTestDB(t))

	if err := s.RemoveFabric(ctx, 42); !errors.Is(err, store.ErrFabricNotFound) {
		t.Errorf("got %v, want ErrFabricNotFound", err)
	}
}

// ─── TestAddNocFailSafe ──────────────────────────────────────────────────────

// TestParityChip_AddNocFailSafe ports chip
// src/credentials/tests/TestFabricTable.cpp:1804 at 043d5633 (TEST_F
// "TestAddNocFailSafe"): an added fabric is listed while it is pending and
// gone after the revert, and a revert after the next one's commit changes
// nothing. chip gives the next one the reverted fabric's index; the counter
// here moves with each allocation and does not go back, as matter.js's
// #nextFabricIndex (packages/protocol/src/fabric/FabricManager.ts:207-208 at
// effbe2151). chip counts the storage keys to
// show that nothing is stored before the commit; this store writes the row at
// once and marks it ([store.FabricRecord].Pending), so the marks are compared
// instead. The certificates and the operational key are other tables' tests.
func TestParityChip_AddNocFailSafe(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := store.New(openTestDB(t))
	want := func(when string, fabrics ...store.FabricRecord) {
		t.Helper()
		got, err := s.ListFabrics(ctx)
		if err != nil || len(got) != len(fabrics) {
			t.Fatalf("%s: %d fabrics (%v), want %d", when, len(got), err, len(fabrics))
		}
		for i, f := range fabrics {
			if g := got[i]; g.FabricIndex != f.FabricIndex || g.FabricID != f.FabricID || g.NodeID != f.NodeID || g.Pending != f.Pending {
				t.Errorf("%s: fabric %+v, want %+v", when, g, f)
			}
		}
	}
	add := func(seed byte, fabricID datatype.FabricID, nodeID datatype.NodeID) store.FabricRecord {
		t.Helper()
		rec := newFabricRecord(0, seed)
		rec.FabricID, rec.NodeID, rec.Pending = fabricID, nodeID, store.FabricPendingAdd
		index, err := s.AddFabric(ctx, rec)
		if err != nil {
			t.Fatal(err)
		}
		rec.FabricIndex = index
		return rec
	}
	want("at the start")

	reverted := add(11, 11, 55)
	want("fabric 11 pending", reverted)
	if kind, err := s.RollbackFabric(ctx, reverted.FabricIndex); err != nil || kind != store.FabricPendingAdd {
		t.Fatalf("the revert ended state %v (%v), want a pending add", kind, err)
	}
	want("fabric 11 reverted")

	kept := add(44, 44, 999)
	if kept.FabricIndex != reverted.FabricIndex+1 {
		t.Errorf("fabric 44 got index %d, want the one after the reverted %d", kept.FabricIndex, reverted.FabricIndex)
	}
	want("fabric 44 pending", kept)
	if err := s.CommitFabric(ctx, kept.FabricIndex); err != nil {
		t.Fatal(err)
	}
	kept.Pending = store.FabricCommitted
	want("fabric 44 committed", kept)

	if _, err := s.RollbackFabric(ctx, kept.FabricIndex); err != nil {
		t.Fatal(err)
	}
	want("a revert after the commit", kept)
}

// ─── TrustedRootCertificates RCAC TLV round-trip ─────────────────────────────

// TestParityChip_TrustedRootCerts_FullRCACTLV_RoundTrip verifies that the
// RootCert field (the full Matter Certificate TLV envelope received via
// AddTrustedRootCertificate) is stored and retrieved byte-for-byte without
// truncation or corruption.
//
// It guards the source of the TrustedRootCertificates attribute
// (OperationalCredentials 0x0004), which serves the whole certificate
// (`fabric.rootCert`, matter.js OperationalCredentialsServer.ts:472-475 at
// effbe2151; `rootCert`, Fabric.ts:70): a store that kept the bare EC public
// key instead of the full TLV envelope could not serve it. chip's
// TestPersistence (src/credentials/tests/TestFabricTable.cpp:1494) loads
// the stored certificate after a restart and compares its public key; that
// every byte is kept is this module's own check.
func TestParityChip_TrustedRootCerts_FullRCACTLV_RoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestDB(t)
	s := store.New(db)

	// Simulate a real RCAC TLV envelope: a 65-byte blob starting with
	// 0x15 (TLV Structure control byte, as in a real Matter Certificate TLV).
	// The store must preserve every byte verbatim — no truncation, no
	// stripping, no re-encoding as bare public key.
	rcacTLV := make([]byte, 65)
	rcacTLV[0] = 0x15 // TLV structure control byte (Matter Certificate TLV)
	rcacTLV[1] = 0x30 // octet string with a context tag (its control byte)
	for i := 2; i < 65; i++ {
		rcacTLV[i] = byte(i) // deterministic fill, detects byte-reorder bugs
	}

	var compID [8]byte
	copy(compID[:], []byte{0xDE, 0xAD, 0xBE, 0xEF, 0x00, 0x01, 0x02, 0x03})

	rec := store.FabricRecord{
		FabricIndex:   0,
		FabricID:      0x1234567890ABCDEF,
		NodeID:        0x0000000000000001,
		RootPublicKey: uncompressedP256Fixture(0xCC),
		RootCert:      rcacTLV, // full RCAC TLV — must survive the round-trip
		VendorID:      0xFFF1,
		Label:         "rcac-parity",
		CompressedID:  compID,
	}

	idx, err := s.AddFabric(ctx, rec)
	if err != nil {
		t.Fatalf("AddFabric: %v", err)
	}

	// Re-attach to the same DB to simulate a daemon restart (same as
	// TestParityChip_Persistence_RoundTrip pattern, but focused on RootCert).
	s2 := store.New(db)
	got, err := s2.GetFabric(ctx, idx)
	if err != nil {
		t.Fatalf("GetFabric after reload: %v", err)
	}

	// RootCert must not be nil — a nil blob means TrustedRootCertificates
	// would omit this fabric's entry.
	if got.RootCert == nil {
		t.Fatal("RootCert is nil after reload — TrustedRootCertificates would serve empty entries")
	}

	// The blob must be byte-for-byte identical — no truncation, no rewrite.
	if len(got.RootCert) != len(rcacTLV) {
		t.Fatalf("RootCert length=%d, want %d (full RCAC TLV must not be truncated)", len(got.RootCert), len(rcacTLV))
	}
	for i := range rcacTLV {
		if got.RootCert[i] != rcacTLV[i] {
			t.Errorf("RootCert[%d]=%02X, want %02X (byte corruption at position %d)", i, got.RootCert[i], rcacTLV[i], i)
			break
		}
	}
}
