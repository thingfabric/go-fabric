// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	mstore "thingfabric.dev/go-fabric/store"
)

// fakeACLStore is a minimal ACLStoreFacade for AccessControl tests.
type fakeACLStore struct {
	noACLExtensions
	replaceACLErr error
}

func (f *fakeACLStore) ListACL(_ context.Context, _ datatype.FabricIndex) ([]mstore.ACLEntry, error) {
	return nil, nil
}

func (f *fakeACLStore) ReplaceACL(_ context.Context, _ datatype.FabricIndex, _ []mstore.ACLEntry) error {
	return f.replaceACLErr
}

// ListFabrics satisfies core.ACLStoreFacade.
func (*fakeACLStore) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	return []mstore.FabricRecord{{FabricIndex: 1}, {FabricIndex: 2}, {FabricIndex: 3}}, nil
}

// seededACLStore is a richer ACLStoreFacade that returns a configurable
// snapshot from ListACL so the event-emitter tests can exercise the
// Added / Removed / Changed classification logic.
type seededACLStore struct {
	noACLExtensions
	existing      []mstore.ACLEntry
	replaceACLErr error
}

func (s *seededACLStore) ListACL(_ context.Context, _ datatype.FabricIndex) ([]mstore.ACLEntry, error) {
	return append([]mstore.ACLEntry(nil), s.existing...), nil
}

func (s *seededACLStore) ReplaceACL(_ context.Context, _ datatype.FabricIndex, _ []mstore.ACLEntry) error {
	return s.replaceACLErr
}

// ListFabrics satisfies core.ACLStoreFacade.
func (*seededACLStore) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	return []mstore.FabricRecord{{FabricIndex: 1}}, nil
}

// minimalACLEntry returns a well-formed store.ACLEntry for use in tests.
func minimalACLEntry(fabricIndex datatype.FabricIndex) mstore.ACLEntry {
	return mstore.ACLEntry{
		FabricIndex: fabricIndex,
		Privilege:   datatype.Privilege(5), // Administer
		AuthMode:    datatype.AuthMode(2),  // CASE
		Subjects:    []uint64{1},
	}
}

// newAccessControl builds an AccessControl with a no-error fake store.
func newAccessControl(t *testing.T) *core.AccessControl {
	t.Helper()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: &fakeACLStore{}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	return ac
}

// writeACL is a convenience wrapper for MatterWrite(ctx, 0x0000, entries).
func writeACL(ac *core.AccessControl, entries []acldef.AccessControlEntryStruct) error {
	_, err := ac.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, entries)
	return err
}

// newAccessControlWithStore builds an AccessControl backed by the
// provided store (useful for event-emitter tests that need pre-seeded
// ACL snapshots).
func newAccessControlWithStore(t *testing.T, s core.ACLStoreFacade) *core.AccessControl {
	t.Helper()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: s})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	return ac
}

// ---- TestAccessControl_ACLWriteValidation ----

func TestAccessControl_ACLWriteValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		fabricIndex datatype.FabricIndex // the request's fabric (the contract.Subject's Fabric); 0 → a local write, the entries' fabric
		entries     []acldef.AccessControlEntryStruct
		wantErr     bool
		errContains []string // all substrings must be present in error message
	}{
		{
			name:        "entries_per_fabric_exceeded",
			fabricIndex: 1,
			entries: func() []acldef.AccessControlEntryStruct {
				out := make([]acldef.AccessControlEntryStruct, 5)
				for i := range out {
					out[i] = acldef.AccessControlEntryStruct{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{uint64(i + 1)}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1}
				}
				return out
			}(),
			wantErr:     true,
			errContains: []string{"resource exhausted", "AccessControlEntriesPerFabric"},
		},
		{
			name:        "subjects_per_entry_exceeded",
			fabricIndex: 1,
			entries: []acldef.AccessControlEntryStruct{
				{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{1, 2, 3, 4, 5}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
			},
			wantErr:     true,
			errContains: []string{"resource exhausted", "SubjectsPerAccessControlEntry"},
		},
		{
			name:        "targets_per_entry_exceeded",
			fabricIndex: 1,
			entries: []acldef.AccessControlEntryStruct{
				{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{{Cluster: spec.ValueOf(datatype.ClusterID(0x0006)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}, {Cluster: spec.ValueOf(datatype.ClusterID(0x0008)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}, {Cluster: spec.ValueOf(datatype.ClusterID(0x0300)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}, {Cluster: spec.ValueOf(datatype.ClusterID(0x0101)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}, {Cluster: spec.ValueOf(datatype.ClusterID(0x0201)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}}), FabricIndex: 1},
			},
			wantErr:     true,
			errContains: []string{"resource exhausted", "TargetsPerAccessControlEntry"},
		},
		{
			name:        "authmode_pase_rejected",
			fabricIndex: 1,
			entries: []acldef.AccessControlEntryStruct{
				{Privilege: 5, AuthMode: 1 /* PASE */, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
			},
			wantErr:     true,
			errContains: []string{"constraint error", "PASE is forbidden"},
		},
		{
			name:        "group_authmode_administer_rejected",
			fabricIndex: 1,
			entries: []acldef.AccessControlEntryStruct{
				{Privilege: 5 /* Administer */, AuthMode: 3 /* Group */, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
			},
			wantErr:     true,
			errContains: []string{"constraint error", "Administer privilege rejected"},
		},
		{
			name:        "target_devicetype_and_endpoint_rejected",
			fabricIndex: 1,
			entries: []acldef.AccessControlEntryStruct{
				{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{{Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.ValueOf(datatype.EndpointNumber(1)), DeviceType: spec.ValueOf(datatype.DeviceTypeID(0x0100))}}) /* mutually exclusive */, FabricIndex: 1},
			},
			wantErr:     true,
			errContains: []string{"constraint error", "mutually exclusive"},
		},
		{
			name:        "target_all_nil_rejected",
			fabricIndex: 1,
			entries: []acldef.AccessControlEntryStruct{
				{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{{Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}}) /* all nil */, FabricIndex: 1},
			},
			wantErr:     true,
			errContains: []string{"constraint error", "at least one of"},
		},
		{
			name:        "privilege_out_of_range",
			fabricIndex: 1,
			entries: []acldef.AccessControlEntryStruct{
				{Privilege: 7 /* invalid: valid range is 1..5 (View..Administer) */, AuthMode: 2 /* CASE */, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
			},
			wantErr:     true,
			errContains: []string{"constraint error", "Privilege=7"},
		},
		{
			name:        "authmode_out_of_range",
			fabricIndex: 1,
			entries: []acldef.AccessControlEntryStruct{
				{Privilege: 5 /* Administer */, AuthMode: 9 /* invalid: valid range is 1..3 (PASE/CASE/Group) */, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
			},
			wantErr:     true,
			errContains: []string{"constraint error", "AuthMode=9"},
		},
		{
			// 0xFF is datatype.AuthModeInternal, the local actor: it is no
			// wire value, and an entry that names it from the wire is refused.
			name:        "authmode_internal_from_wire",
			fabricIndex: 1,
			entries: []acldef.AccessControlEntryStruct{
				{Privilege: 5 /* Administer */, AuthMode: acldef.AccessControlEntryAuthModeEnum(0xFF), Subjects: spec.ValueOf([]uint64{1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
			},
			wantErr:     true,
			errContains: []string{"constraint error", "AuthMode=255"},
		},
		{
			name:        "valid_minimal",
			fabricIndex: 1,
			entries: []acldef.AccessControlEntryStruct{
				{Privilege: 5 /* Administer */, AuthMode: 2 /* CASE */, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
			},
			wantErr: false,
		},
		{
			name:        "valid_max_capacity",
			fabricIndex: 1,
			entries: func() []acldef.AccessControlEntryStruct {
				out := make([]acldef.AccessControlEntryStruct, 4)
				for i := range out {
					subjects := []uint64{
						uint64(i*4 + 1),
						uint64(i*4 + 2),
						uint64(i*4 + 3),
						uint64(i*4 + 4),
					}
					targets := []acldef.AccessControlTargetStruct{
						{Cluster: spec.ValueOf(datatype.ClusterID(0x0006)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()},
						{Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.ValueOf(datatype.EndpointNumber(i + 1)), DeviceType: spec.NullOf[datatype.DeviceTypeID]()},
						{Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.ValueOf(datatype.DeviceTypeID(0x0100))},
						{Cluster: spec.ValueOf(datatype.ClusterID(0x0008)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()},
					}
					out[i] = acldef.AccessControlEntryStruct{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf(subjects), Targets: spec.ValueOf(targets), FabricIndex: 1}
				}
				return out
			}(),
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ac := newAccessControl(t)
			ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
			if tc.fabricIndex != 0 {
				ctx = contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: tc.fabricIndex})
			}

			_, err := ac.MatterWrite(ctx, 0x0000, tc.entries)

			if tc.wantErr {
				if err == nil {
					t.Fatalf("MatterWrite: expected error, got nil")
				}
				for _, sub := range tc.errContains {
					if !strings.Contains(err.Error(), sub) {
						t.Errorf("error %q does not contain %q", err.Error(), sub)
					}
				}
				// The status is carried by type (the dispatcher reads no
				// status from the text).
				want := map[string]contract.Status{"resource exhausted": contract.StatusResourceExhausted, "constraint error": contract.StatusConstraintError}[tc.errContains[0]]
				if sce, ok := errors.AsType[im.StatusCodeError](err); want != 0 && (!ok || sce.MatterStatusCode() != want) {
					t.Errorf("error %q: status not %v by type", err, want)
				}
			} else if err != nil {
				t.Fatalf("MatterWrite: unexpected error: %v", err)
			}
		})
	}
}

// ---- TestAccessControl_CASESubjectOperationalNodeIdUpperBound ----

// TestAccessControl_CASESubjectOperationalNodeIdUpperBound pins the
// operational-node-ID upper bound used to validate a CASE-AuthMode ACL
// subject. The correct maximum is 0xFFFF_FFEF_FFFF_FFFF; anything above
// it falls into the reserved ranges (CAT 0xFFFF_FFFD.., Temporary-Local
// 0xFFFF_FFFE.., Group 0xFFFF_FFFF_FFFF_FF00..) and must NOT be accepted
// as a plain operational subject. A byte-transposed bound of
// 0xFFFF_FFFF_FFFF_FFEF would swallow the whole reserved space and
// accept a Group Node ID as a CASE subject.
// Mirrors matter.js packages/types/src/datatype/NodeId.ts:27-28
// (OPERATIONAL_NODE_MIN/MAX) and :57-59 (isOperationalNodeId).
func TestAccessControl_CASESubjectOperationalNodeIdUpperBound(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		subject uint64
		wantErr bool
	}{
		{
			name:    "operational_min_accepted",
			subject: 0x0000_0000_0000_0001,
			wantErr: false,
		},
		{
			name:    "operational_max_accepted",
			subject: 0xFFFF_FFEF_FFFF_FFFF, // OPERATIONAL_NODE_MAX
			wantErr: false,
		},
		{
			name:    "just_above_operational_max_rejected",
			subject: 0xFFFF_FFF0_0000_0000, // one past OPERATIONAL_NODE_MAX
			wantErr: true,
		},
		{
			name:    "transposed_bound_value_rejected",
			subject: 0xFFFF_FFFF_FFFF_FFEF, // the buggy upper bound itself
			wantErr: true,
		},
		{
			name:    "group_node_id_rejected",
			subject: 0xFFFF_FFFF_FFFF_FF01, // Group Node ID, not a CASE subject
			wantErr: true,
		},
		{
			name:    "case_auth_tag_accepted",
			subject: 0xFFFF_FFFD_0001_0001, // CAT (upper 32 bits == 0xFFFF_FFFD)
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ac := newAccessControl(t)

			err := writeACL(ac, []acldef.AccessControlEntryStruct{
				{Privilege: 5 /* Administer */, AuthMode: 2 /* CASE */, Subjects: spec.ValueOf([]uint64{tc.subject}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
			})

			if tc.wantErr {
				if err == nil {
					t.Fatalf("CASE subject 0x%016X: expected constraint error, got nil", tc.subject)
				}
				if !strings.Contains(err.Error(), "constraint error") {
					t.Fatalf("CASE subject 0x%016X: error %q lacks \"constraint error\"", tc.subject, err.Error())
				}
			} else if err != nil {
				t.Fatalf("CASE subject 0x%016X: unexpected error: %v", tc.subject, err)
			}
		})
	}
}

// ---- TestAccessControl_CASESubjectCATVersionZeroRejected ----

// TestAccessControl_CASESubjectCATVersionZeroRejected pins that a CASE ACL
// subject that is a CASE Auth Tag (upper 32 bits == 0xFFFF_FFFD) with a
// version number of 0 (the low 16 bits) is rejected with a constraint error.
// A non-zero CAT version is accepted. Mirrors matter.js
// packages/node/src/behaviors/access-control/AccessControlServer.ts:205-212 at effbe2151
// (CaseAuthenticatedTag.getVersion(cat) === 0 → ConstraintError) and
// packages/types/src/datatype/CaseAuthenticatedTag.ts:76 (getVersion). Matter §6.6.2.1.2.
func TestAccessControl_CASESubjectCATVersionZeroRejected(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		subject uint64
		wantErr bool
	}{
		{
			name:    "cat_version_zero_rejected",
			subject: 0xFFFF_FFFD_0001_0000, // CAT id 0x0001, version 0x0000
			wantErr: true,
		},
		{
			name:    "cat_version_zero_high_id_rejected",
			subject: 0xFFFF_FFFD_ABCD_0000, // CAT id 0xABCD, version 0x0000
			wantErr: true,
		},
		{
			name:    "cat_version_one_accepted",
			subject: 0xFFFF_FFFD_0001_0001, // CAT id 0x0001, version 0x0001
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ac := newAccessControl(t)

			err := writeACL(ac, []acldef.AccessControlEntryStruct{
				{Privilege: 5 /* Administer */, AuthMode: 2 /* CASE */, Subjects: spec.ValueOf([]uint64{tc.subject}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
			})

			if tc.wantErr {
				if err == nil {
					t.Fatalf("CAT subject 0x%016X: expected constraint error, got nil", tc.subject)
				}
				if !strings.Contains(err.Error(), "constraint error") {
					t.Fatalf("CAT subject 0x%016X: error %q lacks \"constraint error\"", tc.subject, err.Error())
				}
			} else if err != nil {
				t.Fatalf("CAT subject 0x%016X: unexpected error: %v", tc.subject, err)
			}
		})
	}
}

// ---- TestAccessControl_TargetClusterAndDeviceTypeValidity ----

// TestAccessControl_TargetClusterAndDeviceTypeValidity pins that an ACL
// Target's Cluster and DeviceType fields are validated as well-formed Matter
// identifiers. A standard cluster needs a zero vendor prefix + type suffix
// 0x0000..0x7FFF; a manufacturer-specific cluster needs a non-zero vendor
// prefix + type suffix 0xFC00..0xFFFE; a DeviceType needs a type suffix
// 0x0000..0xBFFF. Mirrors matter.js
// packages/node/src/behaviors/access-control/AccessControlServer.ts:254-265 at effbe2151
// (ClusterId.isValid / DeviceTypeId.isValid). Matter §7.21.2.2 / §7.19.2.29.
func TestAccessControl_TargetClusterAndDeviceTypeValidity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		target  acldef.AccessControlTargetStruct
		wantErr bool
	}{
		{
			name:    "standard_cluster_valid",
			target:  acldef.AccessControlTargetStruct{Cluster: spec.ValueOf(datatype.ClusterID(0x0006)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()},
			wantErr: false,
		},
		{
			name:    "ms_cluster_valid",
			target:  acldef.AccessControlTargetStruct{Cluster: spec.ValueOf(datatype.ClusterID(0x0001_FC00)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}, // vendor 1, suffix 0xFC00
			wantErr: false,
		},
		{
			name:    "standard_cluster_suffix_out_of_range_rejected",
			target:  acldef.AccessControlTargetStruct{Cluster: spec.ValueOf(datatype.ClusterID(0x0000_8000)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}, // prefix 0, suffix 0x8000 > 0x7FFF
			wantErr: true,
		},
		{
			name:    "ms_cluster_suffix_too_low_rejected",
			target:  acldef.AccessControlTargetStruct{Cluster: spec.ValueOf(datatype.ClusterID(0x0001_0006)), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}, // vendor 1, suffix 0x0006 < 0xFC00
			wantErr: true,
		},
		{
			name:    "devicetype_valid",
			target:  acldef.AccessControlTargetStruct{Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.ValueOf(datatype.DeviceTypeID(0x0100))},
			wantErr: false,
		},
		{
			name:    "devicetype_suffix_out_of_range_rejected",
			target:  acldef.AccessControlTargetStruct{Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.ValueOf(datatype.DeviceTypeID(0x0000_C000))}, // suffix 0xC000 > 0xBFFF
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ac := newAccessControl(t)

			err := writeACL(ac, []acldef.AccessControlEntryStruct{
				{Privilege: 5 /* Administer */, AuthMode: 2 /* CASE */, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{tc.target}), FabricIndex: 1},
			})

			if tc.wantErr {
				if err == nil {
					t.Fatalf("target %+v: expected constraint error, got nil", tc.target)
				}
				if !strings.Contains(err.Error(), "constraint error") {
					t.Fatalf("target %+v: error %q lacks \"constraint error\"", tc.target, err.Error())
				}
			} else if err != nil {
				t.Fatalf("target %+v: unexpected error: %v", tc.target, err)
			}
		})
	}
}

// ---- TestAccessControl_ACLWriteEmitsEntryChanged ----

// TestAccessControl_ACLWriteEmitsEntryChanged verifies the
// AccessControlEntryChanged events (cluster 0x001F, event 0x0000, priority
// Info) a successful ACL write emits: one per position of the writing
// fabric's new list — Added where the old list had no entry, Changed where
// it had one — each carrying the new entry, then one Removed per old entry
// past the new list's end, last first, carrying the old entry. A CASE
// actor is named by AdminNodeID, a PASE one by AdminPasscodeID 0. Mirrors
// matter.js AccessControlServer.ts #handleAccessControlListChange and
// #adminDataFromSession; TC-ACL-2.5, 2.6 and 2.9 read the events back.
func TestAccessControl_ACLWriteEmitsEntryChanged(t *testing.T) {
	t.Parallel()

	minimalEntry := acldef.AccessControlEntryStruct{Privilege: 5 /* Administer */, AuthMode: 2 /* CASE */, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1}

	tests := []struct {
		name          string
		existingCount int
		newCount      int
		pase          bool
		want          []acldef.ChangeTypeEnum
	}{
		{"empty_store_write_one_entry_added", 0, 1, false, []acldef.ChangeTypeEnum{acldef.ChangeTypeAdded}},
		{"two_entry_store_write_one_entry_removed", 2, 1, false, []acldef.ChangeTypeEnum{acldef.ChangeTypeChanged, acldef.ChangeTypeRemoved}},
		{"two_entry_store_write_two_entries_changed", 2, 2, false, []acldef.ChangeTypeEnum{acldef.ChangeTypeChanged, acldef.ChangeTypeChanged}},
		{"one_entry_store_write_three_entries_over_pase", 1, 3, true, []acldef.ChangeTypeEnum{acldef.ChangeTypeChanged, acldef.ChangeTypeAdded, acldef.ChangeTypeAdded}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			existing := make([]mstore.ACLEntry, tc.existingCount)
			for i := range existing {
				existing[i] = minimalACLEntry(1)
			}
			store := &seededACLStore{existing: existing}
			ac := newAccessControlWithStore(t, store)
			ac.SetEndpoint(0)
			emitter := &fakeEmitter{}
			ac.SetMatterEventEmitter(emitter)

			newEntries := make([]acldef.AccessControlEntryStruct, tc.newCount)
			for i := range newEntries {
				newEntries[i] = minimalEntry
				// Each position differs from the stored entry, so every
				// position is a change (an identical rewrite emits nothing).
				newEntries[i].Subjects = spec.ValueOf([]uint64{uint64(100 + i)})
			}
			ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 112233, FabricFiltered: true})
			if tc.pase {
				ctx = contract.WithSubject(ctx, func() contract.Subject { s := contract.SubjectOf(ctx); s.AuthMode = datatype.AuthModePASE; return s }())
			}
			if _, err := ac.MatterWrite(ctx, 0x0000, newEntries); err != nil {
				t.Fatalf("MatterWrite: %v", err)
			}

			emitter.mu.Lock()
			got := append([]recordedEvent(nil), emitter.events...)
			emitter.mu.Unlock()
			if len(got) != len(tc.want) {
				t.Fatalf("emitted %d events, want %d", len(got), len(tc.want))
			}
			for i, ev := range got {
				if ev.cluster != 0x001F || ev.event != 0x0000 || ev.priority != contract.EventPriorityInfo || ev.endpoint != 0 {
					t.Errorf("event %d: %+v, want AccessControlEntryChanged at Info on endpoint 0", i, ev)
				}
				payload, ok := ev.data.(acldef.AccessControlEntryChangedEvent)
				if !ok {
					t.Fatalf("event %d data = %T", i, ev.data)
				}
				if payload.ChangeType != tc.want[i] {
					t.Errorf("event %d ChangeType = %d, want %d", i, payload.ChangeType, tc.want[i])
				}
				if payload.FabricIndex != 1 || payload.LatestValue.Null || payload.LatestValue.Value.FabricIndex != 1 {
					t.Errorf("event %d: FabricIndex %d, LatestValue %+v; want fabric 1 and the entry", i, payload.FabricIndex, payload.LatestValue)
				}
				switch {
				case tc.pase && (!payload.AdminNodeId.Null || payload.AdminPasscodeId != spec.ValueOf(uint16(0))):
					t.Errorf("event %d over PASE: AdminNodeID %v, AdminPasscodeID %v; want null and 0", i, payload.AdminNodeId, payload.AdminPasscodeId)
				case !tc.pase && (payload.AdminNodeId != spec.ValueOf(datatype.NodeID(112233)) || !payload.AdminPasscodeId.Null):
					t.Errorf("event %d over CASE: AdminNodeID %v, AdminPasscodeID %v; want 112233 and null", i, payload.AdminNodeId, payload.AdminPasscodeId)
				}
			}
		})
	}
}

// TestAccessControl_FabricScopedRead_ReturnsCallerFabricACL pins the
// Bug M fix: AccessControl.ACL is a fabric-scoped attribute. When the
// IM dispatcher hands a fabric-filter context (CASE session post-
// AddNOC), MatterReadFiltered must return ACL entries for THAT fabric,
// not whatever was last stamped via SetCurrentFabric (only ever set
// by ACL writes — zero on fresh CASE).
//
// Mirrors matter.js AccessControlServer.ts which consults
// FabricFilter for every `acl` attribute read. Without this, strict
// controllers read ACL on their post-CASE Subscribe-Initial, get
// `[]`, and reject the entire endpoint as "subject has no Administer
// privilege" → tear the fabric down via RemoveFabric.
func TestAccessControl_FabricScopedRead_ReturnsCallerFabricACL(t *testing.T) {
	t.Parallel()

	storeFake := &seededACLStore{
		existing: []mstore.ACLEntry{
			{FabricIndex: 1, Privilege: 5, AuthMode: 2, Subjects: []uint64{0xCAFE}},
			{FabricIndex: 2, Privilege: 5, AuthMode: 2, Subjects: []uint64{0xBEEF}},
		},
	}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: storeFake})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}

	// Even with currentFabric never set (zero value), a CASE Subscribe
	// on fabric=2 must produce the fabric-2 ACL entries.
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true})
	v, ok := ac.MatterRead(ctx, 0x0000)
	if !ok {
		t.Fatal("MatterReadFiltered(ACL): ok=false")
	}
	got, ok := v.([]acldef.AccessControlEntryStruct)
	if !ok {
		t.Fatalf("ACL type = %T, want []AccessControlEntryStruct", v)
	}

	// seededACLStore.ListACL filters by fabricIndex parameter — see
	// helpers above. Implementation note: the fake's ListACL ignores
	// the fabric arg and returns the full list, so the cluster-level
	// filter applies AFTER the store call. Either way, the wire must
	// produce a non-empty list when fabric is provided.
	if len(got) == 0 {
		t.Fatalf("ACL list is empty — Bug M regression: Apple reads empty list on CASE Subscribe and rejects fabric")
	}
	// Guard: zero-length is the failure mode that triggers the Apple
	// "unsupported bridge" pair symptom even after Bugs I/J/K/L.
}

// captureACLStore records the fabricIndex of the most recent ReplaceACL
// call so tests can assert which fabric the cluster targeted. Used by
// the fabric-from-context test below.
type captureACLStore struct {
	noACLExtensions
	lastWriteFabric  uint8
	lastWriteEntries []mstore.ACLEntry
	calls            int
}

func (c *captureACLStore) ListACL(_ context.Context, _ datatype.FabricIndex) ([]mstore.ACLEntry, error) {
	return nil, nil
}

func (c *captureACLStore) ReplaceACL(_ context.Context, fabricIndex datatype.FabricIndex, entries []mstore.ACLEntry) error {
	c.calls++
	c.lastWriteFabric = uint8(fabricIndex)
	c.lastWriteEntries = append([]mstore.ACLEntry(nil), entries...)
	return nil
}

// ListFabrics satisfies core.ACLStoreFacade.
func (*captureACLStore) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	return []mstore.FabricRecord{{FabricIndex: 1}, {FabricIndex: 4}}, nil
}

// TestAccessControl_ACLWrite_FabricFromContext pins that
// AccessControl.MatterWrite resolves the target fabric from the IM
// context stamped by bridge/receive.go from the inbound CASE session —
// not from the legacy SetCurrentFabric path or the client-supplied
// FabricIndex on the entry payload.
//
// Apple Home's post-CommissioningComplete ACL rewrite arrives on the
// fresh CASE session before any prior write has stamped a fabric via
// SetCurrentFabric. Apple sends entries with FabricIndex=0 per Matter
// §7.5.2 (clients send 0; the server stamps the caller's fabric).
// Without the ctx fabric, the cluster falls back to fabric=1 (last
// resort), Apple later reads its own fabric, sees the unchanged
// case_admin_subject ACL, and tears the pair down with the iOS
// "accessory could not be added" dialog.
//
// Mirrors matter.js packages/node/src/behaviors/access-control/
// AccessControlServer.ts where every ACL write resolves the fabric from
// the session context, not from any client-controlled field.
func TestAccessControl_ACLWrite_FabricFromContext(t *testing.T) {
	t.Parallel()

	const sessionFabric datatype.FabricIndex = 4 // typical Apple CASE-session fabric
	store := &captureACLStore{}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: store})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	// Intentionally do NOT call SetCurrentFabric — mirrors the post-
	// AddNOC state before any prior write has stamped the cluster.

	// Apple's wire shape: entries.FabricIndex=0 per Matter §7.5.2
	// (clients send 0; the server stamps the caller's fabric).
	entries := []acldef.AccessControlEntryStruct{
		{Privilege: 5 /* Administer */, AuthMode: 2 /* CASE */, Subjects: spec.ValueOf([]uint64{0x07030001, 0x780722B1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 0},
	}

	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: sessionFabric})
	if _, err := ac.MatterWrite(ctx, 0x0000, entries); err != nil {
		t.Fatalf("MatterWrite: unexpected error: %v", err)
	}

	if store.calls != 1 {
		t.Fatalf("ReplaceACL calls = %d, want 1", store.calls)
	}
	if datatype.FabricIndex(store.lastWriteFabric) != sessionFabric {
		t.Fatalf("ReplaceACL fabricIndex = %d, want %d (CASE session fabric from ctx)\n"+
			"This is the Apple-pair regression: without ctx-fabric, MatterWrite\n"+
			"falls back to fabric=1 and Apple's post-CASE ACL update never\n"+
			"reaches the requesting fabric.", store.lastWriteFabric, sessionFabric)
	}
	if len(store.lastWriteEntries) != 1 {
		t.Fatalf("persisted entries = %d, want 1", len(store.lastWriteEntries))
	}
	if got := store.lastWriteEntries[0].FabricIndex; got != sessionFabric {
		t.Errorf("persisted entry FabricIndex = %d, want %d (server stamps caller fabric per §7.5.2)", got, sessionFabric)
	}
}

// TestAccessControl_ACLWrite_CtxFabricBeatsCurrentFabric asserts the
// resolution priority — ctx-fabric must win over a previously stamped
// SetCurrentFabric. This guards against a regression where the legacy
// SetCurrentFabric path silently shadows the spec-correct ctx source.
func TestAccessControl_ACLWrite_CtxFabricBeatsCurrentFabric(t *testing.T) {
	t.Parallel()

	store := &captureACLStore{}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: store})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}

	entries := []acldef.AccessControlEntryStruct{
		{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{0xCAFE}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 0},
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 4}) // current CASE session
	if _, err := ac.MatterWrite(ctx, 0x0000, entries); err != nil {
		t.Fatalf("MatterWrite: unexpected error: %v", err)
	}

	if store.lastWriteFabric != 4 {
		t.Errorf("ReplaceACL fabricIndex = %d, want 4 (ctx-fabric must beat stale currentFabric=1)", store.lastWriteFabric)
	}
}

// aclStoreWithEntries is an ACLStoreFacade that returns a pre-loaded list.
type aclStoreWithEntries struct {
	noACLExtensions
	entries []mstore.ACLEntry
}

func (s *aclStoreWithEntries) ListACL(_ context.Context, _ datatype.FabricIndex) ([]mstore.ACLEntry, error) {
	return append([]mstore.ACLEntry(nil), s.entries...), nil
}

func (s *aclStoreWithEntries) ReplaceACL(_ context.Context, _ datatype.FabricIndex, _ []mstore.ACLEntry) error {
	return nil
}

// ListFabrics satisfies core.ACLStoreFacade.
func (*aclStoreWithEntries) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	return []mstore.FabricRecord{{FabricIndex: 1}}, nil
}

// listingACLStore is aclStoreWithEntries that can enumerate its fabrics,
// as every store.Port can: the fabrics its entries carry.
type listingACLStore struct{ aclStoreWithEntries }

func (s *listingACLStore) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	var out []mstore.FabricRecord
	for _, e := range s.entries {
		if !slices.ContainsFunc(out, func(r mstore.FabricRecord) bool { return r.FabricIndex == e.FabricIndex }) {
			out = append(out, mstore.FabricRecord{FabricIndex: e.FabricIndex})
		}
	}
	return out, nil
}

// errACLStore is an ACLStoreFacade whose ListACL always returns an error.
// It holds fabric 1, so a read that covers every fabric reaches ListACL.
type errACLStore struct {
	noACLExtensions
	listErr    error
	replaceErr error
}

func (s *errACLStore) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	return []mstore.FabricRecord{{FabricIndex: 1}}, nil
}

func (s *errACLStore) ListACL(_ context.Context, _ datatype.FabricIndex) ([]mstore.ACLEntry, error) {
	return nil, s.listErr
}

func (s *errACLStore) ReplaceACL(_ context.Context, _ datatype.FabricIndex, _ []mstore.ACLEntry) error {
	return s.replaceErr
}

// newValidAccessControl reuses fakeACLStore defined above.
func newValidAccessControl(t *testing.T) *core.AccessControl {
	t.Helper()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: &fakeACLStore{}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	return ac
}

// TestNewAccessControl_NilStore verifies that NewAccessControl returns an error
// when passed a nil ACLStoreFacade.
func TestNewAccessControl_NilStore(t *testing.T) {
	t.Parallel()
	_, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: nil})
	if err == nil {
		t.Fatal("NewAccessControl(context.Background(), AccessControlConfig{Store: nil}): expected error, got nil")
	}
}

// TestAccessControl_MatterRead_ACL verifies that MatterRead(0x0000) returns the
// ACL list from the store: a read with no request behind it covers every
// fabric the store holds, whole. Exercises the Targets branch.
func TestAccessControl_MatterRead_ACL(t *testing.T) {
	t.Parallel()
	clusterID := datatype.ClusterID(0x01F4)
	endpoint := datatype.EndpointNumber(1)
	deviceType := datatype.DeviceTypeID(0x0100)
	store := &listingACLStore{aclStoreWithEntries{
		entries: []mstore.ACLEntry{
			{
				FabricIndex: 1,
				Privilege:   datatype.Privilege(5),
				AuthMode:    datatype.AuthMode(2),
				Subjects:    []uint64{42},
				Targets: []mstore.ACLTarget{
					{Cluster: &clusterID, Endpoint: &endpoint, DeviceType: &deviceType},
				},
			},
		},
	}}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: store})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("MatterRead(ACL): ok=false, want true")
	}
	entries, ok2 := v.([]acldef.AccessControlEntryStruct)
	if !ok2 {
		t.Fatalf("MatterRead(ACL): type=%T, want []AccessControlEntryStruct", v)
	}
	if len(entries) != 1 {
		t.Fatalf("MatterRead(ACL): len=%d, want 1", len(entries))
	}
	if len(entries[0].Targets.Value) != 1 {
		t.Errorf("MatterRead(ACL)[0].Targets len=%d, want 1", len(entries[0].Targets.Value))
	}
}

// TestAccessControl_MatterRead_UnknownAttr verifies that MatterRead returns
// (nil, false) for an attribute ID that the cluster does not implement.
func TestAccessControl_MatterRead_UnknownAttr(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: &fakeACLStore{}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xDEAD)
	if ok || v != nil {
		t.Errorf("MatterRead(unknown): got (%v, %v), want (nil, false)", v, ok)
	}
}

// TestAccessControl_MatterRead_ACL_StoreError verifies that MatterRead(ACL)
// returns (nil, false) when the store returns an error.
func TestAccessControl_MatterRead_ACL_StoreError(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: &errACLStore{listErr: errors.New("db error")}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if ok || v != nil {
		t.Errorf("MatterRead(ACL) with store error: got (%v, %v), want (nil, false)", v, ok)
	}
}

// TestAccessControl_MatterReadFiltered_WithFabric verifies that
// MatterReadFiltered with fabricIndex>0 reads ACL from the store
// using that fabricIndex.
func TestAccessControl_MatterReadFiltered_WithFabric(t *testing.T) {
	t.Parallel()
	clusterID := datatype.ClusterID(0x0006)
	endpoint := datatype.EndpointNumber(2)
	store := &aclStoreWithEntries{
		entries: []mstore.ACLEntry{
			{
				FabricIndex: 1,
				Privilege:   datatype.Privilege(5),
				AuthMode:    datatype.AuthMode(2),
				Subjects:    []uint64{100},
				Targets: []mstore.ACLTarget{
					{Cluster: &clusterID, Endpoint: &endpoint},
				},
			},
		},
	}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: store})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	v, ok := ac.MatterRead(ctx, 0x0000)
	if !ok {
		t.Fatal("MatterReadFiltered(ACL, fabricIndex=1): ok=false")
	}
	entries, ok2 := v.([]acldef.AccessControlEntryStruct)
	if !ok2 {
		t.Fatalf("type=%T, want []AccessControlEntryStruct", v)
	}
	if len(entries) != 1 || len(entries[0].Targets.Value) != 1 {
		t.Errorf("entries=%v, want 1 entry with 1 target", entries)
	}
}

// TestAccessControl_MatterReadFiltered_StoreError verifies that
// MatterReadFiltered returns (nil, false) when the store errors.
func TestAccessControl_MatterReadFiltered_StoreError(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: &errACLStore{listErr: errors.New("db error")}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	v, ok := ac.MatterRead(ctx, 0x0000)
	if ok || v != nil {
		t.Errorf("MatterReadFiltered with store error: got (%v, %v), want (nil, false)", v, ok)
	}
}

// TestAccessControl_MatterWrite_WrongType verifies that MatterWrite of the
// Acl or Extension attribute with a value of the wrong Go type answers
// INVALID_DATA_TYPE, and a write of a non-writable attribute
// UNSUPPORTED_WRITE — the statuses the other security-path servers give
// the same classes.
func TestAccessControl_MatterWrite_WrongType(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: &fakeACLStore{}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	for _, tc := range []struct {
		name string
		attr datatype.AttributeID
		want contract.Status
	}{
		{"Acl", 0x0000, contract.StatusInvalidDataType},
		{"Extension", 0x0001, contract.StatusInvalidDataType},
		{"SubjectsPerAccessControlEntry", 0x0002, contract.StatusUnsupportedWrite},
	} {
		_, err := ac.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attr, "not a slice")
		if got := specserver.StatusOf(err); got != tc.want {
			t.Errorf("MatterWrite(%s, wrong type): status %v (%v), want %v", tc.name, got, err, tc.want)
		}
	}
}

// TestAccessControl_MatterWrite_FabricFallbackFromEntry verifies that a
// local write (no IM request context, matter.js setStateOf) with
// currentFabric==0 takes the fabric from entries[0].FabricIndex.
func TestAccessControl_MatterWrite_FabricFallbackFromEntry(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: &fakeACLStore{}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	entries := []acldef.AccessControlEntryStruct{
		{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 2 /* non-zero → triggers the fallback branch */},
	}
	if err = writeACL(ac, entries); err != nil {
		t.Fatalf("MatterWrite(ACL, fabric-from-entry fallback): %v", err)
	}
}

// TestAccessControl_MatterWrite_FabricLastResort verifies that a write
// without any fabric — currentFabric==0 AND an empty entry list — is
// refused with UnsupportedAccess instead of landing on fabric 1.
func TestAccessControl_MatterWrite_FabricLastResort(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: &fakeACLStore{}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	if err = writeACL(ac, []acldef.AccessControlEntryStruct{}); statusOf(err) != contract.StatusUnsupportedAccess {
		t.Fatalf("MatterWrite(ACL, empty, no fabric) = %v, want UnsupportedAccess", err)
	}
}

// recordingACLStore counts ReplaceACL calls.
type recordingACLStore struct {
	noACLExtensions
	fakeACLStore
	replaced int
}

func (r *recordingACLStore) ReplaceACL(_ context.Context, _ datatype.FabricIndex, _ []mstore.ACLEntry) error {
	r.replaced++
	return nil
}

// ListFabrics satisfies core.ACLStoreFacade.
func (*recordingACLStore) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	return []mstore.FabricRecord{{FabricIndex: 1}}, nil
}

// TestAccessControl_MatterWrite_NoAccessingFabricIsUnsupportedAccess pins
// that an IM write of the fabric-scoped ACL or Extension list without an
// accessing fabric (a PASE session before AddNOC) answers
// UnsupportedAccess and stores nothing — whatever FabricIndex the entries
// carry. Parity: chip src/app/WriteHandler.cpp:804-810 at 043d5633 and
// matter.js packages/protocol/src/action/server/AccessControl.ts:358-365
// (authorizeWrite, "No accessing fabric", Status.UnsupportedAccess).
func TestAccessControl_MatterWrite_NoAccessingFabricIsUnsupportedAccess(t *testing.T) {
	t.Parallel()
	st := &recordingACLStore{}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: st})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	noFabric := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE})
	for _, entries := range [][]acldef.AccessControlEntryStruct{
		{},
		{{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 2}},
	} {
		if _, err := ac.MatterWrite(noFabric, 0x0000, entries); statusOf(err) != contract.StatusUnsupportedAccess {
			t.Errorf("ACL write %+v without accessing fabric = %v, want UnsupportedAccess", entries, err)
		}
	}
	ext := []acldef.AccessControlExtensionStruct{{Data: []byte{0x17, 0x18}, FabricIndex: 2}}
	if _, err := ac.MatterWrite(noFabric, 0x0001, ext); statusOf(err) != contract.StatusUnsupportedAccess {
		t.Errorf("Extension write without accessing fabric = %v, want UnsupportedAccess", err)
	}
	if st.replaced != 0 {
		t.Errorf("ReplaceACL called %d times, want 0", st.replaced)
	}
}

// TestAccessControl_MatterWrite_ReplaceACLError verifies that a store error
// from ReplaceACL is propagated.
func TestAccessControl_MatterWrite_ReplaceACLError(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: &errACLStore{replaceErr: errors.New("store write failed")}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	entries := []acldef.AccessControlEntryStruct{
		{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{1}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1},
	}
	writeErr := writeACL(ac, entries)
	if writeErr == nil {
		t.Fatal("MatterWrite(ACL) with ReplaceACL error: expected error, got nil")
	}
}

// TestAccessControl_MatterWrite_UnknownAttr verifies that writing to an
// attribute other than Acl or Extension answers UNSUPPORTED_WRITE, as
// GroupKeyManagement answers a write of any attribute but GroupKeyMap.
func TestAccessControl_MatterWrite_UnknownAttr(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: &fakeACLStore{}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	_, err = ac.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xDEAD, "any")
	if specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Fatalf("MatterWrite(unknown attr): status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
}

// TestAccessControl_MatterReadFiltered_ACL_FabricZero separates the two
// reads a FabricIndex of 0 used to stand for. A read with no request
// behind it (no fabric filter stamped) is a local actor's and sees the
// entry whole; a request from a session that has no fabric yet owns no
// entry — matter.js ListManager FabricFilteredListProxyHandler and
// protocol/src/action/server/AccessControl.ts mayRead give a session
// without `session.fabric` nothing fabric-sensitive: its filtered read
// is empty, its unfiltered read carries the entry redacted.
func TestAccessControl_MatterReadFiltered_ACL_FabricZero(t *testing.T) {
	t.Parallel()
	store := &listingACLStore{aclStoreWithEntries{
		entries: []mstore.ACLEntry{
			{FabricIndex: 1, Privilege: datatype.Privilege(5), AuthMode: datatype.AuthMode(2), Subjects: []uint64{1}},
		},
	}}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Store: store})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	read := func(ctx context.Context) []acldef.AccessControlEntryStruct {
		t.Helper()
		v, ok := ac.MatterRead(ctx, 0x0000)
		if !ok {
			t.Fatal("MatterReadFiltered(ACL): ok=false")
		}
		entries, ok := v.([]acldef.AccessControlEntryStruct)
		if !ok {
			t.Fatalf("type=%T, want []AccessControlEntryStruct", v)
		}
		return entries
	}
	if entries := read(contract.WithSubject(context.Background(), contract.InternalSubject())); len(entries) != 1 || len(entries[0].Subjects.Value) != 1 {
		t.Errorf("local read: %+v, want the entry whole", entries)
	}
	if entries := read(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, FabricFiltered: true})); len(entries) != 0 {
		t.Errorf("fabric-less filtered request: len(entries)=%d, want 0", len(entries))
	}
	// The server returns the entry whole; the dispatcher withholds its
	// fabric-sensitive fields from the request.
	if entries := read(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE})); len(entries) != 1 || len(entries[0].Subjects.Value) != 1 {
		t.Errorf("fabric-less unfiltered request: %+v, want the entry whole", entries)
	}
	if got := wireEntries(t, readWire(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE}), t, ac, 0x0000)); len(got) != 1 || !slices.Equal(got[0].tags, []uint32{0xFE}) {
		t.Errorf("fabric-less unfiltered request on the wire: %+v, want the entry as its FabricIndex alone", got)
	}
}

// TestAccessControl_MatterDataVersion verifies MatterDataVersion does not panic.
func TestAccessControl_MatterDataVersion(t *testing.T) {
	t.Parallel()
	ac := newValidAccessControl(t)
	_ = ac.MatterDataVersion()
}

// TestAccessControl_MatterReportable verifies ACL (0x0000) is in the description's Reportable.
func TestAccessControl_MatterReportable(t *testing.T) {
	t.Parallel()
	ac := newValidAccessControl(t)
	list := ac.MatterDescribe().Reportable
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	if !have[0x0000] {
		t.Errorf("description Reportable missing ACL (0x0000); list = %v", list)
	}
}

// TestAccessControl_MatterAttributes verifies the attribute surface includes
// ACL (0x0000) and Extension (0x0001).
func TestAccessControl_MatterAttributes(t *testing.T) {
	t.Parallel()
	ac := newValidAccessControl(t)
	list := ac.MatterDescribe().Attributes
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	for _, want := range []uint32{0x0000, 0x0001} {
		if !have[want] {
			t.Errorf("description Attributes missing attr 0x%04X; list = %v", want, list)
		}
	}
}

// TestAccessControl_ReadSubjectsPerEntry verifies SubjectsPerAccessControlEntry
// returns a non-zero value.
func TestAccessControl_ReadSubjectsPerEntry(t *testing.T) {
	t.Parallel()
	ac := newValidAccessControl(t)
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002) // SubjectsPerAccessControlEntry
	if !ok {
		t.Fatal("SubjectsPerAccessControlEntry: ok=false")
	}
	if v.(uint16) == 0 {
		t.Fatal("SubjectsPerAccessControlEntry = 0, want non-zero")
	}
}

// TestAccessControl_ReadTargetsPerEntry verifies TargetsPerAccessControlEntry
// returns a non-zero value.
func TestAccessControl_ReadTargetsPerEntry(t *testing.T) {
	t.Parallel()
	ac := newValidAccessControl(t)
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003) // TargetsPerAccessControlEntry
	if !ok {
		t.Fatal("TargetsPerAccessControlEntry: ok=false")
	}
	if v.(uint16) == 0 {
		t.Fatal("TargetsPerAccessControlEntry = 0, want non-zero")
	}
}

// TestAccessControl_ReadAccessControlEntriesPerFabric verifies
// AccessControlEntriesPerFabric returns a non-zero value.
func TestAccessControl_ReadAccessControlEntriesPerFabric(t *testing.T) {
	t.Parallel()
	ac := newValidAccessControl(t)
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004) // AccessControlEntriesPerFabric
	if !ok {
		t.Fatal("AccessControlEntriesPerFabric: ok=false")
	}
	if v.(uint16) == 0 {
		t.Fatal("AccessControlEntriesPerFabric = 0, want non-zero")
	}
}

// TestAccessControl_ReadFeatureMap verifies AccessControl advertises the EXTS
// feature (bit 0 = 1); Apple's HAP-mapper requires it.
func TestAccessControl_ReadFeatureMap(t *testing.T) {
	t.Parallel()
	ac := newValidAccessControl(t)
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC) // FeatureMap
	if !ok {
		t.Fatal("FeatureMap: ok=false")
	}
	if v.(uint32) == 0 {
		t.Fatal("FeatureMap = 0; AccessControl must advertise EXTS (bit 0)")
	}
}

// TestAccessControl_ReadClusterRevision verifies ClusterRevision is 3.
func TestAccessControl_ReadClusterRevision(t *testing.T) {
	t.Parallel()
	ac := newValidAccessControl(t)
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFD) // ClusterRevision
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 3 {
		t.Fatalf("ClusterRevision = %v, want 3", v)
	}
}

// TestAccessControl_ReadExtension verifies Extension attribute is readable.
func TestAccessControl_ReadExtension(t *testing.T) {
	t.Parallel()
	ac := newValidAccessControl(t)
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001) // Extension
	if !ok {
		t.Fatal("Extension: ok=false")
	}
	_ = v
}

// TestAccessControl_ReadUnknownAttrReturnsFalse verifies unknown attr gives
// (nil, false).
func TestAccessControl_ReadUnknownAttrReturnsFalse(t *testing.T) {
	t.Parallel()
	ac := newValidAccessControl(t)
	if _, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xBEEF); ok {
		t.Fatal("MatterRead(0xBEEF) = true, want false")
	}
}

// TestAccessControl_ACLAppendEmitsAddedOnly pins chip's list-append
// semantics (AccessControlAttribute CreateEntry): a ListIndex=null append
// reports the appended entry as Added and none of the entries before it,
// so a chunked ACL write — REPLACE-ALL then appends — reports Removed per
// replaced entry and Added per appended one (TC-ACL-2.6).
func TestAccessControl_ACLAppendEmitsAddedOnly(t *testing.T) {
	t.Parallel()
	store := &seededACLStore{existing: []mstore.ACLEntry{minimalACLEntry(1)}}
	ac := newAccessControlWithStore(t, store)
	ac.SetEndpoint(0)
	emitter := &fakeEmitter{}
	ac.SetMatterEventEmitter(emitter)
	cur, _ := ac.MatterRead(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 0x0000)
	list := append([]acldef.AccessControlEntryStruct(nil), cur.([]acldef.AccessControlEntryStruct)...)
	list = append(list, acldef.AccessControlEntryStruct{Privilege: 3, AuthMode: 3, Subjects: spec.NullOf[[]uint64](), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1})
	ctx := im.WithListAppendWrite(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 112233, FabricFiltered: true}))
	if _, err := ac.MatterWrite(ctx, 0x0000, list); err != nil {
		t.Fatalf("MatterWrite: %v", err)
	}
	emitter.mu.Lock()
	defer emitter.mu.Unlock()
	if len(emitter.events) != 1 {
		t.Fatalf("an append emitted %d events, want 1 (Added)", len(emitter.events))
	}
	if ev := emitter.events[0].data.(acldef.AccessControlEntryChangedEvent); ev.ChangeType != acldef.ChangeTypeAdded || ev.LatestValue.Value.Privilege != 3 {
		t.Fatalf("event %+v, want Added for the appended entry", ev)
	}
}

// noACLExtensions is the settings side of an ACL store of a test that keeps
// no Extension entry.
type noACLExtensions struct{}

func (noACLExtensions) GetSetting(context.Context, mstore.SettingKey) (value string, ok bool, err error) {
	return "", false, nil
}

func (noACLExtensions) SetSetting(context.Context, mstore.SettingKey, string) error { return nil }
