// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"reflect"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// encodeExtensionTLV returns a minimal well-formed TLV List — the shape
// AccessControl.Extension's Data field must decode as per matter.js
// AccessControlServer.ts:414-432 at effbe2151 (extensionEntryValidator). Test helper
// for the entries validateAccessControlExtensionData is meant to accept.
func encodeExtensionTLV(t *testing.T) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	enc.StartList(tlv.AnonymousTag())
	if err := enc.EndContainer(); err != nil {
		t.Fatalf("EndContainer: %v", err)
	}
	b, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encoder.Bytes: %v", err)
	}
	return b
}

// TestAccessControl_ExtensionAttributeNeverNil pins that AccessControl
// attribute 0x0001 (Extension) always returns a non-nil empty list, never
// nil/null.  Apple Home and chip-tool both strict-decode the Extension list
// as a TLV Array; a null value triggers an IM StatusResponse INVALID_ACTION
// and Apple tears the fabric down via RemoveFabric after the initial
// Subscribe-Initial.
//
// Mirrors the chip AccessControl cluster server implementation and
// matter.js AccessControlServer.ts which always encodes an empty TLV
// Array for the Extension attribute when no vendor extension is configured.
func TestAccessControl_ExtensionAttributeNeverNil(t *testing.T) {
	t.Parallel()

	ac := newAccessControl(t)

	// Direct MatterRead (no fabric context).
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("Extension (0x0001): ok=false — attribute must be present")
	}
	if v == nil {
		t.Fatal("Extension (0x0001): MatterRead returned nil — must be an empty list, not null")
	}

	// Verify it is a slice type (non-nil empty slice), not any scalar.
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice {
		t.Fatalf("Extension (0x0001): type=%T, want slice", v)
	}
	// Must not be nil slice — nil encodes as TLV Null on the wire, empty
	// slice encodes as TLV Array{} which is what Apple expects.
	if rv.IsNil() {
		t.Fatal("Extension (0x0001): slice is nil — must be a non-nil (possibly empty) slice")
	}
}

// TestAccessControl_ExtensionAttributeNeverNil_FabricFiltered runs the
// same check through the MatterReadFiltered path (CASE session context)
// to confirm that the fabric-filter dispatch does not accidentally convert
// the empty list to nil on the way through.
func TestAccessControl_ExtensionAttributeNeverNil_FabricFiltered(t *testing.T) {
	t.Parallel()

	ac := newAccessControl(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})

	v, ok := ac.MatterRead(ctx, 0x0001)
	if !ok {
		t.Fatal("Extension via MatterReadFiltered: ok=false")
	}
	if v == nil {
		t.Fatal("Extension via MatterReadFiltered: returned nil — must be non-nil empty list")
	}

	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice {
		t.Fatalf("Extension via MatterReadFiltered: type=%T, want slice", v)
	}
	if rv.IsNil() {
		t.Fatal("Extension via MatterReadFiltered: slice is nil — must be non-nil empty list")
	}
	if rv.Len() != 0 {
		t.Fatalf("Extension via MatterReadFiltered: len=%d, want 0 (no vendor extensions configured)", rv.Len())
	}
}

// TestAccessControl_Extension_WriteAndReadBack verifies that writing to
// Extension (0x0001) persists the entries and MatterRead returns them back.
func TestAccessControl_Extension_WriteAndReadBack(t *testing.T) {
	t.Parallel()

	ac := newAccessControl(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})

	data := encodeExtensionTLV(t)
	entries := []acldef.AccessControlExtensionStruct{
		{Data: data, FabricIndex: 1},
	}
	if _, err := ac.MatterWrite(ctx, 0x0001, entries); err != nil {
		t.Fatalf("MatterWrite Extension: %v", err)
	}

	v, ok := ac.MatterRead(ctx, 0x0001)
	if !ok {
		t.Fatal("MatterReadFiltered Extension after write: ok=false")
	}
	got, ok := v.([]acldef.AccessControlExtensionStruct)
	if !ok {
		t.Fatalf("Extension read-back type = %T, want []acldef.AccessControlExtensionStruct", v)
	}
	if len(got) != 1 {
		t.Fatalf("Extension read-back len = %d, want 1", len(got))
	}
	if !bytes.Equal(got[0].Data, data) {
		t.Errorf("Extension Data = %v, want %v", got[0].Data, data)
	}
}

// TestAccessControl_Extension_Write_InvalidTLV rejects a Data blob that
// does not decode as a well-formed TLV List — matter.js
// AccessControlServer.ts:414-432 at effbe2151 (extensionEntryValidator) rejects the
// same shape with ConstraintError so a garbage write cannot wedge a
// later fabric-scoped read.
func TestAccessControl_Extension_Write_InvalidTLV(t *testing.T) {
	t.Parallel()

	ac := newAccessControl(t)
	entries := []acldef.AccessControlExtensionStruct{
		{Data: []byte{0x01, 0x02, 0x03}},
	}
	if _, err := ac.MatterWrite(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 0x0001, entries); statusOf(err) != contract.StatusConstraintError {
		t.Fatalf("MatterWrite Extension with non-TLV Data: %v (status %v), want CONSTRAINT_ERROR", err, statusOf(err))
	}
}

// TestAccessControl_Extension_Write_MoreThanOneEntryPerFabric rejects a
// write carrying more than one entry — every entry in a single write is
// stamped to the writer's own fabric, so more than one entry always
// means more than one entry for that fabric. Mirrors matter.js
// AccessControlServer.ts:343-361 at effbe2151
// (#validateAccessControlExtensionChanges): "Extension list must
// contain a single entry" (ConstraintError).
func TestAccessControl_Extension_Write_MoreThanOneEntryPerFabric(t *testing.T) {
	t.Parallel()

	ac := newAccessControl(t)
	data := encodeExtensionTLV(t)
	entries := []acldef.AccessControlExtensionStruct{
		{Data: data},
		{Data: data},
	}
	// matter.js answers ConstraintError ("Extension list must contain a
	// single entry", AccessControlServer.ts:356-357).
	if _, err := ac.MatterWrite(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 0x0001, entries); statusOf(err) != contract.StatusConstraintError {
		t.Fatalf("MatterWrite Extension with 2 entries: %v (status %v), want CONSTRAINT_ERROR", err, statusOf(err))
	}
}

// TestAccessControl_ExtensionWriteEmitsExtensionChanged verifies that a
// successful MatterWrite to the Extension attribute (0x0001) emits
// exactly one AccessControlExtensionChanged event (cluster 0x001F,
// event 0x0001) at priority Info, with ChangeType derived from the
// per-fabric list-length delta — mirroring
// TestAccessControl_ACLWriteEmitsEntryChanged for the sibling
// AccessControlEntryChanged event. Before this fix the event was
// declared in the description's Events() but never emitted (the write path itself
// was unreachable — see TestAccessControl_Extension_Write_TooLarge's
// history).
func TestAccessControl_ExtensionWriteEmitsExtensionChanged(t *testing.T) {
	t.Parallel()

	ac := newAccessControl(t)
	ac.SetEndpoint(0)

	emitter := &fakeEmitter{}
	ac.SetMatterEventEmitter(emitter)

	data := encodeExtensionTLV(t)
	fab1 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})

	// First write: 0 -> 1 entry => Added.
	if _, err := ac.MatterWrite(fab1, 0x0001, []acldef.AccessControlExtensionStruct{{Data: data}}); err != nil {
		t.Fatalf("first MatterWrite: unexpected error: %v", err)
	}
	// Rewriting the same list changes nothing and reports nothing — matter.js
	// emits on extension$Changed only.
	if _, err := ac.MatterWrite(fab1, 0x0001, []acldef.AccessControlExtensionStruct{{Data: data}}); err != nil {
		t.Fatalf("identical MatterWrite: unexpected error: %v", err)
	}
	// Second write: 1 -> 1 different entry => Changed.
	other := []byte{0x17, 0x24, 0x01, 0x07, 0x18} // a list holding context tag 1 = 7
	if _, err := ac.MatterWrite(fab1, 0x0001, []acldef.AccessControlExtensionStruct{{Data: other}}); err != nil {
		t.Fatalf("second MatterWrite: unexpected error: %v", err)
	}
	// Third write: 1 -> 0 entries => Removed.
	if _, err := ac.MatterWrite(fab1, 0x0001, []acldef.AccessControlExtensionStruct{}); err != nil {
		t.Fatalf("third MatterWrite: unexpected error: %v", err)
	}

	emitter.mu.Lock()
	got := append([]recordedEvent(nil), emitter.events...)
	emitter.mu.Unlock()

	wantChangeTypes := []acldef.ChangeTypeEnum{
		acldef.ChangeTypeAdded,
		acldef.ChangeTypeChanged,
		acldef.ChangeTypeRemoved,
	}
	// LatestValue is the entry written, or for a removal the entry removed
	// (the selection of the entry by change type was held by nothing).
	wantLatest := [][]byte{data, other, other}
	if len(got) != len(wantChangeTypes) {
		t.Fatalf("expected %d emitted events, got %d", len(wantChangeTypes), len(got))
	}
	for i, ev := range got {
		if ev.cluster != 0x001F {
			t.Errorf("event %d: cluster = 0x%04X, want 0x001F (AccessControl)", i, ev.cluster)
		}
		if ev.event != 0x0001 {
			t.Errorf("event %d: event = 0x%04X, want 0x0001 (AccessControlExtensionChanged)", i, ev.event)
		}
		if ev.priority != contract.EventPriorityInfo {
			t.Errorf("event %d: priority = %v, want Info", i, ev.priority)
		}
		payload, ok := ev.data.(acldef.AccessControlExtensionChangedEvent)
		if !ok {
			t.Fatalf("event %d: data = %T, want AccessControlExtensionChangedEvent", i, ev.data)
		}
		if payload.ChangeType != wantChangeTypes[i] {
			t.Errorf("event %d: ChangeType = %d, want %d", i, payload.ChangeType, wantChangeTypes[i])
		}
		if payload.FabricIndex != 1 {
			t.Errorf("event %d: FabricIndex = %d, want 1", i, payload.FabricIndex)
		}
		if payload.LatestValue.Null || !bytes.Equal(payload.LatestValue.Value.Data, wantLatest[i]) {
			t.Errorf("event %d: LatestValue = %+v, want the entry with Data % X", i, payload.LatestValue, wantLatest[i])
		}
	}
}

// TestAccessControl_Extension_Write_TooLarge rejects entries with Data > 128 bytes.
func TestAccessControl_Extension_Write_TooLarge(t *testing.T) {
	t.Parallel()

	ac := newAccessControl(t)
	bigData := make([]byte, 129)
	entries := []acldef.AccessControlExtensionStruct{
		{Data: bigData},
	}
	// Data is "max 128" in the model (access-control.element.ts:206), a
	// constraint error.
	if _, err := ac.MatterWrite(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 0x0001, entries); statusOf(err) != contract.StatusConstraintError {
		t.Fatalf("MatterWrite Extension with 129-byte Data: %v (status %v), want CONSTRAINT_ERROR", err, statusOf(err))
	}
}

// TestAccessControl_DropFabric_PurgesEntry verifies that
// MatterDropFabric deletes the fabric's stored Extension entry and
// bumps DataVersion.
func TestAccessControl_DropFabric_PurgesEntry(t *testing.T) {
	t.Parallel()

	ac := newAccessControl(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	data := encodeExtensionTLV(t)
	if _, err := ac.MatterWrite(ctx, 0x0001, []acldef.AccessControlExtensionStruct{{Data: data}}); err != nil {
		t.Fatalf("MatterWrite Extension: %v", err)
	}
	before := ac.MatterDataVersion()

	if err := ac.MatterDropFabric(context.Background(), 1); err != nil {
		t.Error(err)
	}

	v, ok := ac.MatterRead(ctx, 0x0001)
	if !ok {
		t.Fatal("MatterReadFiltered Extension after purge: ok=false")
	}
	got, ok := v.([]acldef.AccessControlExtensionStruct)
	if !ok {
		t.Fatalf("Extension read-back type = %T, want []acldef.AccessControlExtensionStruct", v)
	}
	if len(got) != 0 {
		t.Errorf("Extension entries after MatterDropFabric = %d, want 0", len(got))
	}
	if after := ac.MatterDataVersion(); after == before {
		t.Errorf("DataVersion did not change after MatterDropFabric: still %d", after)
	}
}

// TestAccessControl_DropFabric_ReusedFabricIndexDoesNotInheritStaleData
// reproduces the scenario the finding named directly: controller A is
// commissioned on fabric index 1 and writes Extension metadata; the
// operator removes it; controller B is later commissioned and assigned
// the SAME fabric index (indices are reused — AddNOC allocates from the
// store's free indices). B must read back an empty Extension list, not
// A's leftover data.
func TestAccessControl_DropFabric_ReusedFabricIndexDoesNotInheritStaleData(t *testing.T) {
	t.Parallel()

	ac := newAccessControl(t)
	ctxA := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	if _, err := ac.MatterWrite(ctxA, 0x0001, []acldef.AccessControlExtensionStruct{{Data: encodeExtensionTLV(t)}}); err != nil {
		t.Fatalf("controller A MatterWrite Extension: %v", err)
	}

	// Controller A is unpaired: RemoveFabric's teardown purges fabric 1.
	if err := ac.MatterDropFabric(context.Background(), 1); err != nil {
		t.Error(err)
	}

	// Controller B is commissioned and assigned the same fabric index 1.
	ctxB := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	v, ok := ac.MatterRead(ctxB, 0x0001)
	if !ok {
		t.Fatal("controller B MatterReadFiltered Extension: ok=false")
	}
	got, ok := v.([]acldef.AccessControlExtensionStruct)
	if !ok {
		t.Fatalf("controller B Extension read-back type = %T, want []acldef.AccessControlExtensionStruct", v)
	}
	if len(got) != 0 {
		t.Errorf("controller B inherited %d stale Extension entries from the removed controller A, want 0", len(got))
	}
}

// TestAccessControl_DropFabric_NoEntryIsNoop verifies that
// purging a fabric with no stored Extension entry does not bump
// DataVersion — a subscriber must not see a spurious change report for
// a fabric that never wrote anything.
func TestAccessControl_DropFabric_NoEntryIsNoop(t *testing.T) {
	t.Parallel()

	ac := newAccessControl(t)
	before := ac.MatterDataVersion()
	if err := ac.MatterDropFabric(context.Background(), 3); err != nil {
		t.Error(err)
	}
	if after := ac.MatterDataVersion(); after != before {
		t.Errorf("DataVersion changed (%d -> %d) purging a fabric with no Extension entry", before, after)
	}
}

// settingsACLStore is a fakeACLStore that keeps the Extension entries.
type settingsACLStore struct {
	fakeACLStore
	settings map[string]string
}

func (s *settingsACLStore) GetSetting(_ context.Context, key store.SettingKey) (value string, ok bool, err error) {
	v, ok := s.settings[key.Name()]
	return v, ok, nil
}

func (s *settingsACLStore) SetSetting(_ context.Context, key store.SettingKey, value string) error {
	s.settings[key.Name()] = value
	return nil
}

// TestAccessControl_ExtensionSurvivesARestart pins that the Extension
// attribute is persisted: a server built on the same store after a reboot
// serves what the controller wrote, and a removed fabric's entry stays gone.
// matter.js persists it as fabric-scoped state; TC-ACL-2.10 step 9 reboots
// the DUT between write and read.
func TestAccessControl_ExtensionSurvivesARestart(t *testing.T) {
	t.Parallel()
	st := &settingsACLStore{settings: map[string]string{}}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true})
	data := encodeExtensionTLV(t)
	if _, err := ac.MatterWrite(ctx, 0x0001, []acldef.AccessControlExtensionStruct{{Data: data}}); err != nil {
		t.Fatalf("MatterWrite Extension: %v", err)
	}

	rebooted, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	v, _ := rebooted.MatterRead(ctx, 0x0001)
	got, _ := v.([]acldef.AccessControlExtensionStruct)
	if len(got) != 1 || !bytes.Equal(got[0].Data, data) || got[0].FabricIndex != 2 {
		t.Fatalf("after restart: %+v, want the written entry on fabric 2", got)
	}

	if err := rebooted.MatterDropFabric(context.Background(), 2); err != nil {
		t.Error(err)
	}
	again, _ := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: st})
	v, _ = again.MatterRead(ctx, 0x0001)
	if got, _ := v.([]acldef.AccessControlExtensionStruct); len(got) != 0 {
		t.Fatalf("a removed fabric's extension came back after a restart: %+v", got)
	}
}

// TestAccessControl_Extension_RejectsAnonymousListMembers pins the
// test plan's D_BAD_ELEM (TC-ACL-2.3 step 13): a list whose member has no
// tag is not a valid extension, as matter.js's TlvTaggedList decode rejects
// it; the test plan's valid D_OK_SINGLE (a profile-tagged string) passes.
func TestAccessControl_Extension_RejectsAnonymousListMembers(t *testing.T) {
	t.Parallel()
	ac := newAccessControl(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	badElem := []byte{0x17, 0x10, 0x02, 'h', 'i', 0x18}
	if _, err := ac.MatterWrite(ctx, 0x0001, []acldef.AccessControlExtensionStruct{{Data: badElem}}); statusOf(err) != contract.StatusConstraintError {
		t.Fatalf("an anonymous list member: %v (status %v), want CONSTRAINT_ERROR", err, statusOf(err))
	}
	okSingle := []byte{0x17, 0xD0, 0x00, 0x00, 0xF1, 0xFF, 0x01, 0x00, 0x02, 'h', 'i', 0x18}
	if _, err := ac.MatterWrite(ctx, 0x0001, []acldef.AccessControlExtensionStruct{{Data: okSingle}}); err != nil {
		t.Fatalf("a profile-tagged member was rejected: %v", err)
	}
}
