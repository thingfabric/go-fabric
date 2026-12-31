// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Error-injection tests: every Store method called against a closed *sql.DB must
// return a non-nil error. closedStore opens a fresh DB, closes it immediately,
// and wraps it in a Store. All subsequent operations fail with
// "sql: database is closed", exercising every error-return branch.

package store_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// closedStore opens a fresh DB, immediately closes it, and wraps it in a Store.
// Every method call on the returned Store will fail with "sql: database is closed".
func closedStore(t *testing.T) *mstore.Store {
	t.Helper()
	db := openTestDB(t)
	_ = db.Close() // close before returning — all subsequent ops fail
	return mstore.New(db)
}

func TestFabric_AddFabric_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	_, err := s.AddFabric(context.Background(), mstore.FabricRecord{FabricIndex: 1})
	if err == nil {
		t.Error("AddFabric on closed DB: want error, got nil")
	}
}

func TestFabric_GetFabric_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	_, err := s.GetFabric(context.Background(), 1)
	if err == nil {
		t.Error("GetFabric on closed DB: want error, got nil")
	}
}

func TestFabric_ListFabrics_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	_, err := s.ListFabrics(context.Background())
	if err == nil {
		t.Error("ListFabrics on closed DB: want error, got nil")
	}
}

func TestFabric_UpdateFabricLabel_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	err := s.UpdateFabricLabel(context.Background(), 1, "new")
	if err == nil {
		t.Error("UpdateFabricLabel on closed DB: want error, got nil")
	}
}

func TestFabric_RemoveFabric_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	err := s.RemoveFabric(context.Background(), 1)
	if err == nil {
		t.Error("RemoveFabric on closed DB: want error, got nil")
	}
}

func TestACL_ListACL_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	_, err := s.ListACL(context.Background(), 1)
	if err == nil {
		t.Error("ListACL on closed DB: want error, got nil")
	}
}

func TestACL_ReplaceACL_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	err := s.ReplaceACL(context.Background(), 1, []mstore.ACLEntry{
		{Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{1}},
	})
	if err == nil {
		t.Error("ReplaceACL on closed DB: want error, got nil")
	}
}

func TestResumption_Upsert_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	err := s.UpsertResumption(context.Background(), mstore.ResumptionRecord{
		FabricIndex:  1,
		PeerNodeID:   0x1234,
		ResumptionID: make([]byte, 16),
		SharedSecret: make([]byte, 32),
	})
	if err == nil {
		t.Error("UpsertResumption on closed DB: want error, got nil")
	}
}

func TestResumption_GetByID_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	_, err := s.GetResumptionByID(context.Background(), make([]byte, 16))
	if err == nil {
		t.Error("GetResumptionByID on closed DB: want error, got nil")
	}
}

func TestResumption_GetByPeer_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	_, err := s.GetResumptionByPeer(context.Background(), 1, 0x1234)
	if err == nil {
		t.Error("GetResumptionByPeer on closed DB: want error, got nil")
	}
}

func TestResumption_Remove_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	_, err := s.RemoveResumption(context.Background(), 1, 0x1234)
	if err == nil {
		t.Error("RemoveResumption on closed DB: want error, got nil")
	}
}

func TestGroupKeys_UpsertGroupKeySet_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	err := s.UpsertGroupKeySet(context.Background(), mstore.GroupKeySet{FabricIndex: 1})
	if err == nil {
		t.Error("UpsertGroupKeySet on closed DB: want error, got nil")
	}
}

func TestGroupKeys_GetGroupKeySet_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	_, err := s.GetGroupKeySet(context.Background(), 1, 0)
	if err == nil {
		t.Error("GetGroupKeySet on closed DB: want error, got nil")
	}
}

func TestGroupKeys_ListGroupKeySets_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	_, err := s.ListGroupKeySets(context.Background(), 1)
	if err == nil {
		t.Error("ListGroupKeySets on closed DB: want error, got nil")
	}
}

func TestGroupKeys_RemoveGroupKeySet_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	err := s.RemoveGroupKeySet(context.Background(), 1, 0)
	if err == nil {
		t.Error("RemoveGroupKeySet on closed DB: want error, got nil")
	}
}

func TestGroupKeys_SetGroupKeyMapping_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	err := s.SetGroupKeyMapping(context.Background(), mstore.GroupKeyMapping{FabricIndex: 1, GroupID: 1, GroupKeySetID: 0})
	if err == nil {
		t.Error("SetGroupKeyMapping on closed DB: want error, got nil")
	}
}

func TestGroupKeys_RemoveGroupKeyMapping_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	err := s.RemoveGroupKeyMapping(context.Background(), 1, 1)
	if err == nil {
		t.Error("RemoveGroupKeyMapping on closed DB: want error, got nil")
	}
}

func TestGroupKeys_ListGroupKeyMappings_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	_, err := s.ListGroupKeyMappings(context.Background(), 1)
	if err == nil {
		t.Error("ListGroupKeyMappings on closed DB: want error, got nil")
	}
}

// TestSettingsAndTables_ClosedDB: the settings, metadata, server
// subscription, OTA provider, group table, thermostat preset and
// per-fabric resumption calls report the closed database.
func TestSettingsAndTables_ClosedDB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := closedStore(t)
	calls := map[string]func() error{
		"GetSetting":         func() error { _, _, err := s.GetSetting(ctx, mstore.SettingNodeLabel); return err },
		"SetSetting":         func() error { return s.SetSetting(ctx, mstore.SettingNodeLabel, "x") },
		"GetMetadataCounter": func() error { _, _, err := s.GetMetadataCounter(ctx, mstore.MetadataKeyEventNumber); return err },
		"SetMetadataCounter": func() error { return s.SetMetadataCounter(ctx, mstore.MetadataKeyEventNumber, 1) },
		"SaveServerSubscription": func() error {
			return s.SaveServerSubscription(ctx, 1, 1, 0x1234, []byte{1})
		},
		"DeleteServerSubscription":          func() error { return s.DeleteServerSubscription(ctx, 1) },
		"DeleteServerSubscriptionsByFabric": func() error { return s.DeleteServerSubscriptionsByFabric(ctx, 1) },
		"LoadServerSubscriptions":           func() error { _, err := s.LoadServerSubscriptions(ctx); return err },
		"ClearServerSubscriptions":          func() error { return s.ClearServerSubscriptions(ctx) },
		"ListDefaultOTAProviders":           func() error { _, err := s.ListDefaultOTAProviders(ctx); return err },
		"ReplaceDefaultOTAProviders":        func() error { return s.ReplaceDefaultOTAProviders(ctx, 1, nil) },
		"RemoveGroupTableEntry":             func() error { return s.RemoveGroupTableEntry(ctx, 1, 1) },
		"ListGroupTable":                    func() error { _, err := s.ListGroupTable(ctx, 1); return err },
		"LoadThermostatPresets":             func() error { _, _, _, err := s.LoadThermostatPresets(ctx, "ep"); return err },
		"SaveThermostatPresets":             func() error { return s.SaveThermostatPresets(ctx, "ep", []byte{1}, nil) },
		"DeleteEndpointRecords":             func() error { return s.DeleteEndpointRecords(ctx, "ep") },
		"RemoveResumptionsByFabric":         func() error { return s.RemoveResumptionsByFabric(ctx, 1) },
		"ListGroupcastGroups":               func() error { _, err := s.ListGroupcastGroups(ctx, 1); return err },
		"ListICDRegistrations":              func() error { _, err := s.ListICDRegistrations(ctx); return err },
		"ReplaceICDRegistrations":           func() error { return s.ReplaceICDRegistrations(ctx, 1, nil) },
	}
	for name, call := range calls {
		if err := call(); err == nil {
			t.Errorf("%s on closed DB: want error, got nil", name)
		}
	}
}

// TestPortGrowth_ClosedDB: the port's later methods fail on a closed
// database too (store/port.go: after the backend is closed every method
// returns a non-nil error).
func TestPortGrowth_ClosedDB(t *testing.T) {
	t.Parallel()
	s := closedStore(t)
	ctx := context.Background()
	vendor := datatype.VendorID(1)
	_, owedErr := s.OwedFabricEvents(ctx)
	for name, err := range map[string]error{
		"DeleteSettings":                 s.DeleteSettings(ctx, mstore.Setting("a")),
		"DeleteSettingsWithPrefix":       s.DeleteSettingsWithPrefix(ctx, "a."),
		"ReplaceGroupKeyMappings":        s.ReplaceGroupKeyMappings(ctx, 1, nil),
		"UpdateFabricVendorVerification": s.UpdateFabricVendorVerification(ctx, 1, mstore.FabricVendorUpdate{VendorID: &vendor}),
		"OwedFabricEvents":               owedErr,
		"AckOwedFabricEvent":             s.AckOwedFabricEvent(ctx, 1),
	} {
		if err == nil {
			t.Errorf("%s on closed DB: want error, got nil", name)
		}
	}
}
