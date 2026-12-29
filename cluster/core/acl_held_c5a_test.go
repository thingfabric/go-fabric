// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// holdACLStoreA1 is a dropACLStore whose next ListACL, once armed, reads
// its answer and then holds the caller until release closes.
type holdACLStoreA1 struct {
	*dropACLStore
	hold             atomic.Bool
	entered, release chan struct{}
}

func (s *holdACLStoreA1) ListACL(ctx context.Context, f datatype.FabricIndex) ([]store.ACLEntry, error) {
	rows, err := s.dropACLStore.ListACL(ctx, f)
	if s.hold.CompareAndSwap(true, false) {
		close(s.entered)
		<-s.release
	}
	return rows, err
}

// TestAccessControlReadMarkDoesNotOutliveADropA1: an Acl read that saw a
// fabric's rows, held by the store while the fabric is removed and its
// drop runs to the end, does not mark the fabric again behind the drop —
// the drop advanced the fabric's drop epoch the read noted before its
// list: a second drop of the fabric reports nothing. The read does not
// hold writeMu, so the drop does not wait for it.
func TestAccessControlReadMarkDoesNotOutliveADropA1(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const f datatype.FabricIndex = 3
	st := &holdACLStoreA1{
		dropACLStore: &dropACLStore{acl: map[uint8][]store.ACLEntry{uint8(f): {dropAdmin(uint8(f))}}, fabrics: []datatype.FabricIndex{f}},
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	a, err := NewAccessControl(context.Background(), AccessControlConfig{Version: versiontest.Profile(), Store: st})
	if err != nil {
		t.Fatal(err)
	}
	heard := threadChangeListener(t, a)

	st.hold.Store(true)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		a.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: f, FabricFiltered: true}), acldef.AttrAcl)
	}()
	<-st.entered // the read holds the rows it saw
	st.removeFabric(uint8(f))
	dropDone := make(chan struct{})
	go func() {
		defer close(dropDone)
		_ = a.MatterDropFabric(ctx, f)
	}()
	<-dropDone // the drop ran while the read held its rows
	close(st.release)
	<-readDone
	if got := heard.take(); !slices.Equal(got, []datatype.AttributeID{acldef.AttrAcl}) {
		t.Fatalf("the drop reported %v, want [Acl]", got)
	}

	v0 := a.MatterDataVersion()
	if err := a.MatterDropFabric(ctx, f); err != nil {
		t.Fatal(err)
	}
	if got := heard.take(); len(got) != 0 {
		t.Errorf("a second drop of the removed fabric reported %v: the read marked it again after the first drop", got)
	}
	if v := a.MatterDataVersion(); v != v0 {
		t.Errorf("a second drop moved the DataVersion %d → %d", v0, v)
	}
}

// TestAccessControlLocalEntryMarksItsFabricA1: an entry a local actor
// appends with EnsureEntry to a fabric that held no Acl rows marks the
// fabric: its removal is reported as the Acl shrinking, and the
// DataVersion moved at the append.
func TestAccessControlLocalEntryMarksItsFabricA1(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const f datatype.FabricIndex = 3
	st := &dropACLStore{acl: map[uint8][]store.ACLEntry{1: {dropAdmin(1)}}, fabrics: []datatype.FabricIndex{1, f}}
	a, err := NewAccessControl(context.Background(), AccessControlConfig{Version: versiontest.Profile(), Store: st})
	if err != nil {
		t.Fatal(err)
	}
	heard := threadChangeListener(t, a)
	// The node's own Operate entry, as node/local_acl.go appends it.
	v0 := a.MatterDataVersion()
	if added, err := a.EnsureEntry(ctx, contract.ACLEntry{FabricIndex: f, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeCASE}); err != nil || !added {
		t.Fatalf("EnsureEntry = %v, %v; want the entry stored", added, err)
	}
	if a.MatterDataVersion() == v0 {
		t.Error("the local entry did not move the DataVersion")
	}
	st.removeFabric(uint8(f))
	if err := a.MatterDropFabric(ctx, f); err != nil {
		t.Fatal(err)
	}
	if got := heard.take(); !slices.Equal(got, []datatype.AttributeID{acldef.AttrAcl}) {
		t.Errorf("the removal of a fabric holding only the node's own entry reported %v, want [Acl]", got)
	}
}

// TestAccessControlReadMarkDoesNotOutliveAnEmptyWriteP8G: an Acl read
// that saw a fabric's rows, held by the store while a write replaces the
// fabric's list with an empty one, does not mark the fabric again behind
// the write — clearing the mark advances the fabric's epoch the read
// noted. The fabric's later drop then reports no Acl shrink and leaves
// the DataVersion alone.
func TestAccessControlReadMarkDoesNotOutliveAnEmptyWriteP8G(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const f datatype.FabricIndex = 3
	st := &holdACLStoreA1{
		dropACLStore: &dropACLStore{acl: map[uint8][]store.ACLEntry{uint8(f): {dropAdmin(uint8(f))}}, fabrics: []datatype.FabricIndex{f}},
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	a, err := NewAccessControl(ctx, AccessControlConfig{Version: versiontest.Profile(), Store: st})
	if err != nil {
		t.Fatal(err)
	}
	heard := threadChangeListener(t, a)

	st.hold.Store(true)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		a.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: f, FabricFiltered: true}), acldef.AttrAcl)
	}()
	<-st.entered // the read holds the rows it saw
	if _, err := a.MatterWrite(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: f, FabricFiltered: true}), acldef.AttrAcl, []acldef.AccessControlEntryStruct{}); err != nil {
		t.Fatalf("empty Acl write: %v", err)
	}
	close(st.release)
	<-readDone
	heard.take()

	v0 := a.MatterDataVersion()
	if err := a.MatterDropFabric(ctx, f); err != nil {
		t.Fatal(err)
	}
	if got := heard.take(); len(got) != 0 {
		t.Errorf("the drop after the empty write reported %v: the read marked the fabric again behind the write", got)
	}
	if v := a.MatterDataVersion(); v != v0 {
		t.Errorf("the drop moved the DataVersion %d → %d", v0, v)
	}
}
