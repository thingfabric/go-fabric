// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAdminEntryClearsAnExtensionThatFailedToLoadA1: a fabric's stored
// Extension the store could not read at construction is cleared when a
// new fabric's default admin entry is installed at that index, so the
// next construction does not load it as the new fabric's own.
func TestAdminEntryClearsAnExtensionThatFailedToLoadA1(t *testing.T) {
	t.Parallel()
	const f datatype.FabricIndex = 2
	key := "access_control.extension.2"
	st := &p7ExtStore{settingsACLStore: settingsACLStore{settings: map[string]string{key: hex.EncodeToString(encodeExtensionTLV(t))}}}
	st.getErr = errors.New("busy")
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: st})
	if err != nil {
		t.Fatal(err)
	}
	st.getErr = nil
	ac.NotifyAdminEntryInstalled(contract.ACLEntry{FabricIndex: f, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{0x1002}})
	if v := st.settings[key]; v != "" {
		t.Errorf("after the new fabric's admin entry the setting still holds %q", v)
	}
	again, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: st})
	if err != nil {
		t.Fatal(err)
	}
	if held := again.MatterHeldFabrics(); len(held) != 0 {
		t.Errorf("held after restart: %v, want none — the new fabric %d loaded the old one's Extension", held, f)
	}
}
