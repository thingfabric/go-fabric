// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// replaceFailingExtStore is a p7ExtStore whose ReplaceACL answers
// replaceErr when it is set.
type replaceFailingExtStore struct {
	*p7ExtStore
	replaceErr error
}

func (s *replaceFailingExtStore) ReplaceACL(ctx context.Context, fabric datatype.FabricIndex, entries []mstore.ACLEntry) error {
	if s.replaceErr != nil {
		return s.replaceErr
	}
	return s.p7ExtStore.ReplaceACL(ctx, fabric, entries)
}

// wantStoreFailure fails t unless err answers FAILURE and still reaches
// errHostBusy through errors.Is: the host's status in the store's error
// does not reach the wire.
func wantStoreFailure(t *testing.T, what string, err error) {
	t.Helper()
	if got := specserver.StatusOf(err); got != contract.StatusFailure {
		t.Errorf("%s with a host status from the store: %v (status %v), want FAILURE", what, err, got)
	}
	if !errors.Is(err, errHostBusy) {
		t.Errorf("%s: %v does not reach the store's error through errors.Is", what, err)
	}
}

// Every AccessControl write whose store fails answers FAILURE, whatever
// the store's error carries. chip maps INVALID_ARGUMENT, NOT_FOUND and
// NO_MEMORY on this write and returns every other error unchanged
// (access-control-cluster.cpp:376-401 at 043d5633).
func TestACLStoreHostStatusIsFailure(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true})
	ext := func(t *testing.T) []acldef.AccessControlExtensionStruct {
		t.Helper()
		return []acldef.AccessControlExtensionStruct{{Data: encodeExtensionTLV(t), FabricIndex: 2}}
	}

	t.Run("fabric list on a write", func(t *testing.T) {
		t.Parallel()
		st, ac := heldExtensionStore(t)
		st.listErr = errHostBusy
		_, err := ac.MatterWrite(ctx, 0x0001, []acldef.AccessControlExtensionStruct{})
		wantStoreFailure(t, "Extension write over a failing fabric list", err)
	})
	t.Run("ACL write", func(t *testing.T) {
		t.Parallel()
		st, _ := heldExtensionStore(t)
		rs := &replaceFailingExtStore{p7ExtStore: st, replaceErr: errHostBusy}
		ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: rs})
		if err != nil {
			t.Fatal(err)
		}
		entry := acldef.AccessControlEntryStruct{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{0x1122}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 2}
		_, err = ac.MatterWrite(ctx, 0x0000, []acldef.AccessControlEntryStruct{entry})
		wantStoreFailure(t, "ACL write", err)
	})
	t.Run("Extension persist", func(t *testing.T) {
		t.Parallel()
		st, ac := heldExtensionStore(t)
		st.setErr = errHostBusy
		_, err := ac.MatterWrite(ctx, 0x0001, []acldef.AccessControlExtensionStruct{})
		wantStoreFailure(t, "Extension write", err)
	})
	t.Run("owed clear before an Extension write", func(t *testing.T) {
		t.Parallel()
		st, ac := heldExtensionStore(t)
		failedDrop(t, st, ac)
		st.setErr = errHostBusy
		_, err := ac.MatterWrite(ctx, 0x0001, ext(t))
		wantStoreFailure(t, "Extension write over an owed clear", err)
	})
}

// Compile-time check that the wrapper still satisfies the store the
// AccessControl constructor takes.
var _ core.ACLStoreFacade = (*replaceFailingExtStore)(nil)
