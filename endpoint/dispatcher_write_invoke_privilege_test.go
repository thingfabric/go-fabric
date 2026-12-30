// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

package endpoint

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	"thingfabric.dev/go-fabric/internal/failsafetest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// stubACLStore is a minimal [mattercore.ACLStoreFacade] used only to
// construct a real AccessControl cluster server. The dispatcher takes the
// write privilege from the schema and the server's description, never from
// the backing store, so the facade need not hold any data.
type stubACLStore struct{ noACLExtensions }

func (stubACLStore) ListACL(_ context.Context, _ datatype.FabricIndex) ([]store.ACLEntry, error) {
	return nil, nil
}

func (stubACLStore) ReplaceACL(_ context.Context, _ datatype.FabricIndex, _ []store.ACLEntry) error {
	return nil
}

// ListFabrics satisfies core.ACLStoreFacade.
func (stubACLStore) ListFabrics(context.Context) ([]store.FabricRecord, error) {
	return []store.FabricRecord{{FabricIndex: 1}}, nil
}

var _ mattercore.ACLStoreFacade = stubACLStore{}

// recordingACLStore is a [mattercore.ACLStoreFacade] that counts
// ReplaceACL calls, so a test can assert that a denied write never
// reached the persistent ACL table.
type recordingACLStore struct {
	noACLExtensions
	replaced int
}

func (r *recordingACLStore) ListACL(_ context.Context, _ datatype.FabricIndex) ([]store.ACLEntry, error) {
	return nil, nil
}

func (r *recordingACLStore) ReplaceACL(_ context.Context, _ datatype.FabricIndex, _ []store.ACLEntry) error {
	r.replaced++
	return nil
}

// ListFabrics satisfies core.ACLStoreFacade.
func (*recordingACLStore) ListFabrics(context.Context) ([]store.FabricRecord, error) {
	return []store.FabricRecord{{FabricIndex: 1}}, nil
}

var _ mattercore.ACLStoreFacade = (*recordingACLStore)(nil)

// stubOpCredsStore is a minimal [mattercore.StoreFacade] used only to
// construct a real OperationalCredentials cluster server. Same rationale
// as [stubACLStore]: the invoke privilege comes from the schema and the
// server's description.
type stubOpCredsStore struct{}

func (stubOpCredsStore) ListFabrics(_ context.Context) ([]store.FabricRecord, error) {
	return nil, nil
}

func (stubOpCredsStore) GetFabric(_ context.Context, _ datatype.FabricIndex) (store.FabricRecord, error) {
	return store.FabricRecord{}, nil
}

func (stubOpCredsStore) AddFabric(_ context.Context, _ store.FabricRecord, _ ...datatype.FabricIndex) (datatype.FabricIndex, error) {
	return 0, nil
}

func (stubOpCredsStore) UpdateFabricLabel(_ context.Context, _ datatype.FabricIndex, _ string) error {
	return nil
}

func (stubOpCredsStore) UpdateFabricNodeID(_ context.Context, _ datatype.FabricIndex, _ datatype.NodeID) error {
	return nil
}

func (stubOpCredsStore) RemoveFabric(_ context.Context, _ datatype.FabricIndex) error { return nil }

func (stubOpCredsStore) UpsertIdentity(_ context.Context, _ store.IdentityRecord) error { return nil }

func (stubOpCredsStore) GetIdentity(_ context.Context, _ datatype.FabricIndex) (store.IdentityRecord, error) {
	return store.IdentityRecord{}, nil
}

func (stubOpCredsStore) ReplaceACL(_ context.Context, _ datatype.FabricIndex, _ []store.ACLEntry) error {
	return nil
}

func (stubOpCredsStore) UpsertGroupKeySet(_ context.Context, _ store.GroupKeySet) error { return nil }

func (stubOpCredsStore) UpdateFabricCredentials(context.Context, datatype.FabricIndex, store.FabricCredentials) error {
	return nil
}

func (stubOpCredsStore) CommitFabric(context.Context, datatype.FabricIndex) error { return nil }

func (stubOpCredsStore) UpdateFabricVendorVerification(context.Context, datatype.FabricIndex, store.FabricVendorUpdate) error {
	return nil
}

func (stubOpCredsStore) OwedFabricEvents(context.Context) ([]store.OwedFabricEvent, error) {
	return nil, nil
}

func (stubOpCredsStore) AckOwedFabricEvent(context.Context, uint64) error { return nil }

func (stubOpCredsStore) RollbackFabric(context.Context, datatype.FabricIndex) (store.FabricPending, error) {
	return store.FabricCommitted, nil
}

func (stubOpCredsStore) GetSetting(context.Context, store.SettingKey) (value string, ok bool, err error) {
	return "", false, nil
}

func (stubOpCredsStore) SetSettings(context.Context, map[store.SettingKey]string) error { return nil }

var _ mattercore.StoreFacade = stubOpCredsStore{}

// plainClusterID is an arbitrary cluster ID distinct from AccessControl
// (0x001F), OperationalCredentials (0x003E) and GeneralCommissioning
// (0x0030): Thermostat's. It stands in for an ordinary cluster whose
// [contract.ClusterDescription] raises no privilege, so the dispatcher
// answers what the schema gives each attribute and command of it.
const plainClusterID datatype.ClusterID = 0x0201

// privilegeTestTopology builds a root endpoint (ID 0) mounting real
// AccessControl / OperationalCredentials / GeneralCommissioning cluster
// servers — three root clusters with attributes and commands above
// Operate — plus one plain [fakeServerFull] (from dispatcher_test.go) representing
// a cluster with no elevated-privilege requirements at all.
func privilegeTestTopology(t *testing.T) *Topology {
	t.Helper()
	acl, err := mattercore.NewAccessControl(context.Background(), mattercore.AccessControlConfig{Version: versiontest.Profile(), Store: stubACLStore{}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	opc, err := mattercore.NewOperationalCredentials(mattercore.OpcredsConfig{Version: versiontest.Profile(), Store: stubOpCredsStore{}, FailSafe: failsafetest.Control(t)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	gc, err := mattercore.NewGeneralCommissioning(mattercore.GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: failsafetest.BasicInformation(t), FailSafeContext: &failsafetest.Role{}})
	if err != nil {
		t.Fatalf("NewGeneralCommissioning: %v", err)
	}
	plain := &fakeServerFull{id: uint32(plainClusterID)}

	return &Topology{
		Version: versiontest.Profile(),
		Endpoints: []*Endpoint{
			rootEndpointWith(acl, opc, gc, plain),
			{Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}, // aggregator
		},
		VendorID: 0xFFF1, ProductID: 0x8000,
	}
}

// =============================================================================
// MinWritePrivilege / MinInvokePrivilege value tests
// =============================================================================

// TestTopologyDispatcher_MinWritePrivilege locks the per-attribute write
// privilege the dispatcher reports for the mounted root clusters, the
// Operate default for non-elevated attributes and View for a path that does
// not resolve. Mirrors Matter §9.10.6 (AccessControl.ACL /
// Extension → Administer) and matter.js
// packages/model/src/standard/elements/access-control.element.ts:31,35 +
// general-commissioning.element.ts:26 at 2fc8945be.
func TestTopologyDispatcher_MinWritePrivilege(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(privilegeTestTopology(t))

	const (
		accessControlID   uint32 = 0x001F
		generalCommID     uint32 = 0x0030
		accessControlACL  uint32 = 0x0000
		accessControlExt  uint32 = 0x0001
		accessControlCap  uint32 = 0x0002 // SubjectsPerAccessControlEntry — "R V", read-only
		gcBreadcrumb      uint32 = 0x0000
		gcCommissioningIn uint32 = 0x0001 // BasicCommissioningInfo — "R V", read-only
	)

	tests := []struct {
		name      string
		endpoint  datatype.EndpointNumber
		cluster   datatype.ClusterID
		attribute datatype.AttributeID
		want      datatype.Privilege
	}{
		{"AccessControl.ACL requires Administer", 0, datatype.ClusterID(accessControlID), datatype.AttributeID(accessControlACL), 5},
		{"AccessControl.Extension requires Administer", 0, datatype.ClusterID(accessControlID), datatype.AttributeID(accessControlExt), 5},
		// A read-only attribute needs View only: both references answer
		// UNSUPPORTED_WRITE between the View pass and the write-privilege
		// pass (AttributeWriteResponse.ts:222, AttributeWriteResponse.ts:238-241, AttributeWriteResponse.ts:243-248 at
		// 2fc8945be; chip src/app/WriteHandler.cpp:776, WriteHandler.cpp:789-790, WriteHandler.cpp:793-794
		// at 043d5633). At Operate a View subject would be answered UNSUPPORTED_ACCESS.
		{"AccessControl read-only attribute needs View", 0, datatype.ClusterID(accessControlID), datatype.AttributeID(accessControlCap), 1},
		// GeneralCommissioning.Breadcrumb is itself Administer-gated
		// (Matter §11.10, access "RW VA") — not the Operate-level control
		// case one might expect from a "commissioning" attribute.
		{"GeneralCommissioning.Breadcrumb requires Administer", 0, datatype.ClusterID(generalCommID), datatype.AttributeID(gcBreadcrumb), 5},
		{"GeneralCommissioning read-only attribute needs View", 0, datatype.ClusterID(generalCommID), datatype.AttributeID(gcCommissioningIn), 1},
		// Thermostat.LocalTemperature "R V", OccupiedHeatingSetpoint "RW VO".
		{"plain cluster read-only attribute needs View", 0, plainClusterID, 0x0000, 1},
		{"plain cluster writable attribute defaults to Operate", 0, plainClusterID, 0x0012, 3},
		{"a global attribute needs View", 0, plainClusterID, 0xFFFD, 1},
		// A path that does not resolve needs View only: the View pass
		// precedes the existence checks, the write privilege applies to
		// an attribute that exists (matter.js
		// packages/protocol/src/action/server/AttributeWriteResponse.ts:207-248
		// at 2fc8945be; chip src/app/WriteHandler.cpp CheckWriteAllowed).
		{"unmounted cluster on a real endpoint needs View", 0, 0x9999, 0x0000, 1},
		{"unmounted endpoint needs View", 42, datatype.ClusterID(accessControlID), datatype.AttributeID(accessControlACL), 1},
		{"unmounted endpoint needs View for BridgedDeviceBasicInformation.NodeLabel", 42, 0x0039, 0x0005, 1},
		{"unlisted attribute of a mounted cluster needs View", 0, datatype.ClusterID(accessControlID), 0x0777, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := d.MinWritePrivilege(tt.endpoint, tt.cluster, tt.attribute)
			if got != tt.want {
				t.Errorf("MinWritePrivilege(ep=%d, cluster=0x%04X, attr=0x%04X) = %d, want %d",
					tt.endpoint, tt.cluster, tt.attribute, got, tt.want)
			}
		})
	}
}

// TestTopologyDispatcher_MinInvokePrivilege locks the per-command invoke
// privilege the dispatcher reports for the mounted root clusters, plus the
// Operate-default fallback. Mirrors Matter §11.18 (OperationalCredentials
// commands → Administer) + §11.10 (GeneralCommissioning.ArmFailSafe /
// SetRegulatoryConfig / CommissioningComplete → Administer) and the
// matching matter.js element files.
func TestTopologyDispatcher_MinInvokePrivilege(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(privilegeTestTopology(t))

	const (
		opCredsID          uint32             = 0x003E
		generalCommID      uint32             = 0x0030
		opCredsRemoveFab   uint32             = 0x0A
		opCredsUnmappedCmd datatype.CommandID = 0x99 // no command uses this id — exercises the default branch
		gcArmFailSafe      uint32             = 0x00
		gcUnmappedCmd      datatype.CommandID = 0x99
	)

	tests := []struct {
		name     string
		endpoint datatype.EndpointNumber
		cluster  datatype.ClusterID
		command  datatype.CommandID
		want     datatype.Privilege
	}{
		{"OperationalCredentials.RemoveFabric requires Administer", 0, datatype.ClusterID(opCredsID), datatype.CommandID(opCredsRemoveFab), 5},
		{"OperationalCredentials unmapped command defaults to Operate", 0, datatype.ClusterID(opCredsID), opCredsUnmappedCmd, 3},
		{"GeneralCommissioning.ArmFailSafe requires Administer", 0, datatype.ClusterID(generalCommID), datatype.CommandID(gcArmFailSafe), 5},
		{"GeneralCommissioning unmapped command defaults to Operate", 0, datatype.ClusterID(generalCommID), gcUnmappedCmd, 3},
		{"plain cluster command defaults to Operate", 0, plainClusterID, 0x00, 3},
		{"unmounted cluster on a real endpoint defaults to Operate", 0, 0x9999, 0x00, 3},
		// A path that does not resolve needs Operate only: matter.js
		// resolves the model's limits for it, but the Operate pass and the
		// existence checks come first, so the model's privilege is never
		// reached (packages/protocol/src/action/server/CommandInvokeResponse.ts:247-284
		// at 2fc8945be).
		{"unmounted endpoint needs Operate", 42, datatype.ClusterID(opCredsID), datatype.CommandID(opCredsRemoveFab), 3},
		{"unmounted endpoint needs Operate for Identify.Identify", 42, 0x0003, 0x00, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := d.MinInvokePrivilege(tt.endpoint, tt.cluster, tt.command)
			if got != tt.want {
				t.Errorf("MinInvokePrivilege(ep=%d, cluster=0x%04X, cmd=0x%02X) = %d, want %d",
					tt.endpoint, tt.cluster, tt.command, got, tt.want)
			}
		})
	}
}

// =============================================================================
// im.HandleWrite / im.HandleInvokeRequest enforcement
// =============================================================================

// privilegeEnforcementCtx builds a context carrying a CASE fabric filter
// (fabricIndex=1, the fabric fakeACLLister entries are keyed against in
// this file) plus an arbitrary subject. The ACL entries used throughout
// this file grant a wildcard Subjects list (via [caseEntry]), so the
// subject's exact identity does not need to match anything — only the
// entry's Privilege is under test.
func privilegeEnforcementCtx() context.Context {
	const anySubject uint64 = 0x00000000_0001B669
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	return contract.WithSubject(ctx, func() contract.Subject {
		s := contract.SubjectOf(ctx)
		s.NodeID = datatype.NodeID(anySubject)
		s.CATs = nil
		return s
	}())
}

// TestHandleWriteRequest_EnforcesElevatedWritePrivilege verifies that a
// WriteRequest against AccessControl.ACL from a
// fabric whose only ACL entry grants Operate is rejected with
// StatusUnsupportedAccess — a flat Operate gate on writes would let it
// through. Mirrors matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts:243-248 at
// 2fc8945be (the access pass at the attribute's write privilege) and chip
// src/app/WriteHandler.cpp:792-794 at 043d5633.
func TestHandleWriteRequest_EnforcesElevatedWritePrivilege(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(privilegeTestTopology(t))
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeOperate, nil)}})

	req := im.WriteRequest{
		Writes: []im.AttributeWrite{
			{Path: concreteAttrPath(0, 0x001F, 0x0000), Value: im.AttributeValue{Value: uint8(0)}},
		},
	}
	resp := im.HandleWrite(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), req).Response
	if len(resp.Responses) != 1 {
		t.Fatalf("want 1 response, got %d", len(resp.Responses))
	}
	if got := resp.Responses[0].Status.Status; got != contract.StatusUnsupportedAccess {
		t.Errorf("AccessControl.ACL write from an Operate-only fabric: status = 0x%02X, want StatusUnsupportedAccess (0x%02X)",
			got, contract.StatusUnsupportedAccess)
	}
}

// TestHandleInvokeRequest_EnforcesElevatedInvokePrivilege is the invoke
// counterpart: OperationalCredentials.RemoveFabric from an Operate-only
// fabric must be rejected with StatusUnsupportedAccess before the command
// ever reaches the cluster server. Mirrors matter.js
// packages/protocol/src/action/server/CommandInvokeResponse.ts:279-285 at
// 2fc8945be (the access pass at the command's privilege) and chip
// src/app/InteractionModelEngine.cpp:1843-1853 at 043d5633 (the command's
// invoke privilege, checked before it is dispatched).
func TestHandleInvokeRequest_EnforcesElevatedInvokePrivilege(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(privilegeTestTopology(t))
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeOperate, nil)}})

	req := im.InvokeRequest{
		Invokes: []im.CommandInvocation{
			{Path: concreteCmdPath(0, 0x003E, 0x0A)},
		},
	}
	resp := im.HandleInvokeRequest(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), req)
	if len(resp.Responses) != 1 {
		t.Fatalf("want 1 response, got %d", len(resp.Responses))
	}
	entry := resp.Responses[0]
	if !entry.IsStatus || entry.Status.Status != contract.StatusUnsupportedAccess {
		t.Errorf("OperationalCredentials.RemoveFabric invoke from an Operate-only fabric: isStatus=%v status = 0x%02X, want StatusUnsupportedAccess (0x%02X)",
			entry.IsStatus, entry.Status.Status, contract.StatusUnsupportedAccess)
	}
}

// TestHandleWriteRequest_AdministerPrivilegeNotBlockedByGate verifies that
// an ACL entry granting Administer clears the elevated-write gate — the
// gate is privilege-scoped, not a permanent deny. The downstream
// cluster-specific write outcome (success or a decode/validation error) is
// out of scope; only the ACL gate itself is under test here.
func TestHandleWriteRequest_AdministerPrivilegeNotBlockedByGate(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(privilegeTestTopology(t))
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeAdminister, nil)}})

	req := im.WriteRequest{
		Writes: []im.AttributeWrite{
			{Path: concreteAttrPath(0, 0x001F, 0x0000), Value: im.AttributeValue{Value: uint8(0)}},
		},
	}
	resp := im.HandleWrite(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), req).Response
	if len(resp.Responses) != 1 {
		t.Fatalf("want 1 response, got %d", len(resp.Responses))
	}
	if got := resp.Responses[0].Status.Status; got == contract.StatusUnsupportedAccess {
		t.Errorf("AccessControl.ACL write from an Administer fabric must clear the ACL gate; got StatusUnsupportedAccess")
	}
}

// TestHandleInvokeRequest_AdministerPrivilegeNotBlockedByGate is the
// invoke counterpart of
// [TestHandleWriteRequest_AdministerPrivilegeNotBlockedByGate].
func TestHandleInvokeRequest_AdministerPrivilegeNotBlockedByGate(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(privilegeTestTopology(t))
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeAdminister, nil)}})

	req := im.InvokeRequest{
		Invokes: []im.CommandInvocation{
			{Path: concreteCmdPath(0, 0x003E, 0x0A)},
		},
	}
	resp := im.HandleInvokeRequest(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), req)
	if len(resp.Responses) != 1 {
		t.Fatalf("want 1 response, got %d", len(resp.Responses))
	}
	entry := resp.Responses[0]
	if entry.IsStatus && entry.Status.Status == contract.StatusUnsupportedAccess {
		t.Errorf("OperationalCredentials.RemoveFabric invoke from an Administer fabric must clear the ACL gate; got StatusUnsupportedAccess")
	}
}

// TestHandleWriteRequest_OperateAttributeNotBlockedByPrivilegeGate is the
// control case: an Operate-privilege fabric writing a plain,
// non-elevated attribute must sail through the gate unblocked, proving
// the per-element privilege check does not over-reject ordinary writes.
// The target is a writable Thermostat attribute (OccupiedHeatingSetpoint
// 0x0012, access "RW VO") so the outcome isolates the privilege gate from
// the schema read-only-write gate (schema.VersionProfile.AttributeWritable).
func TestHandleWriteRequest_OperateAttributeNotBlockedByPrivilegeGate(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(privilegeTestTopology(t))
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeOperate, nil)}})

	req := im.WriteRequest{
		Writes: []im.AttributeWrite{
			{Path: concreteAttrPath(0, plainClusterID, 0x0012), Value: im.AttributeValue{Value: uint8(1)}},
		},
	}
	resp := im.HandleWrite(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), req).Response
	if len(resp.Responses) != 1 {
		t.Fatalf("want 1 response, got %d", len(resp.Responses))
	}
	if got := resp.Responses[0].Status.Status; got != contract.StatusSuccess {
		t.Errorf("Operate-fabric write to a non-elevated attribute: status = 0x%02X, want StatusSuccess (the fake cluster's write always succeeds)", got)
	}
}

// TestHandleWriteRequest_RejectsWildcardAttributePath proves that a write
// whose path omits the attribute id never reaches a cluster server. The
// requested path carries no attribute, so no per-attribute write privilege
// can be resolved before dispatch; an Operate-only subject would otherwise
// pass a flat Operate gate and then have the value fanned out over every
// attribute the cluster exposes — including AccessControl.ACL, which is
// Administer-gated. Matter reserves wildcard paths for Read/Subscribe;
// mirrors matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts:287-292
// (a wildcard write without a cluster or an attribute id is InvalidAction)
// and :318-319 (without an attribute id) at 2fc8945be.
func TestHandleWriteRequest_RejectsWildcardAttributePath(t *testing.T) {
	t.Parallel()
	aclStore := &recordingACLStore{}
	acl, err := mattercore.NewAccessControl(context.Background(), mattercore.AccessControlConfig{Version: versiontest.Profile(), Store: aclStore})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	topo := &Topology{
		Version: versiontest.Profile(),
		Endpoints: []*Endpoint{
			rootEndpointWith(acl),
			{Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E},
		},
		VendorID: 0xFFF1, ProductID: 0x8000,
	}
	d := NewTopologyDispatcher(topo)
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeOperate, nil)}})

	// Wildcard attribute: endpoint + cluster named, attribute omitted.
	wildcardAttr := im.ConcreteAttributePath{
		Endpoint: 0, HasEndpoint: true,
		Cluster: 0x001F, HasCluster: true,
	}
	entries := []acldef.AccessControlEntryStruct{
		{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{0x0000000000010001}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct]()},
	}
	req := im.WriteRequest{
		Writes: []im.AttributeWrite{
			{Path: wildcardAttr, Value: im.AttributeValue{Value: entries}},
		},
	}
	resp := im.HandleWrite(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), req).Response
	if aclStore.replaced != 0 {
		t.Errorf("wildcard-attribute write from an Operate-only subject rewrote the ACL table (%d ReplaceACL calls); the Administer gate was bypassed", aclStore.replaced)
	}
	if resp.Status != contract.StatusInvalidAction {
		t.Errorf("wildcard-attribute write: status = 0x%02X, want StatusInvalidAction (0x%02X) for the whole write", resp.Status, contract.StatusInvalidAction)
	}
}

// TestHandleWriteRequest_WildcardEndpointAuthorizesEveryResolvedEndpoint
// proves that a wildcard-endpoint write is authorized where it resolves,
// not against the un-expanded request path. The subject's only ACE targets
// endpoint 0, so the write must land on endpoint 0 and be silently skipped
// on the bridged endpoint — a wildcard path discloses only authorized
// locations. Mirrors matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts:333-352
// (#writeAttributeForWildcard authorizes each resolved attribute at its own
// location and returns without a status on denial).
func TestHandleWriteRequest_WildcardEndpointAuthorizesEveryResolvedEndpoint(t *testing.T) {
	t.Parallel()
	rootSrv := &recordingServer{id: uint32(plainClusterID), attrs: []datatype.AttributeID{0x0012}}
	bridgedSrv := &recordingServer{id: uint32(plainClusterID), attrs: []datatype.AttributeID{0x0012}}
	topo := &Topology{
		Version: versiontest.Profile(),
		Endpoints: []*Endpoint{
			rootEndpointWith(rootSrv),
			{Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E},
			{Version: versiontest.Profile(), ID: 3, Source: recordingSource{srv: bridgedSrv}},
		},
		VendorID: 0xFFF1, ProductID: 0x8000,
	}
	d := NewTopologyDispatcher(topo)
	onlyRoot := datatype.EndpointNumber(0)
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{
		caseEntry(1, datatype.PrivilegeOperate, []contract.ACLTarget{{Endpoint: &onlyRoot}}),
	}})

	// Wildcard endpoint, concrete cluster + attribute (Thermostat
	// OccupiedHeatingSetpoint, access "RW VO").
	wildcardEndpoint := im.ConcreteAttributePath{
		Cluster: plainClusterID, HasCluster: true,
		Attribute: 0x0012, HasAttribute: true,
	}
	req := im.WriteRequest{
		Writes: []im.AttributeWrite{
			{Path: wildcardEndpoint, Value: im.AttributeValue{Value: int16(2000)}},
		},
	}
	resp := im.HandleWrite(privilegeEnforcementCtx(), d, contract.SubjectOf(privilegeEnforcementCtx()), req).Response

	if len(bridgedSrv.writeCalls) != 0 {
		t.Errorf("wildcard-endpoint write reached endpoint 3 (calls=%v), which the subject's ACE targets do not cover", bridgedSrv.writeCalls)
	}
	if len(rootSrv.writeCalls) != 1 {
		t.Errorf("wildcard-endpoint write on the authorized endpoint 0: calls=%v, want exactly one", rootSrv.writeCalls)
	}
	for _, r := range resp.Responses {
		if r.Path.Endpoint != 0 {
			t.Errorf("wildcard-endpoint write disclosed a status for the unauthorized endpoint %d", r.Path.Endpoint)
		}
	}
}

// TestTopologyDispatcher_MinReadPrivilege locks the read privilege the
// dispatcher reports: the data model's (schema.VersionProfile.AttributeReadPrivilege),
// View for an attribute the data
// model reads at View, and View for a path that does not resolve — an
// attribute its cluster does not list included, so a View subject is told
// that it is absent (matter.js
// packages/protocol/src/action/server/AttributeReadResponse.ts:250-274 at
// 2fc8945be: the View pass, the existence statuses, then readLevel).
func TestTopologyDispatcher_MinReadPrivilege(t *testing.T) {
	t.Parallel()
	d := NewTopologyDispatcher(privilegeTestTopology(t))
	tests := []struct {
		name      string
		endpoint  datatype.EndpointNumber
		cluster   datatype.ClusterID
		attribute datatype.AttributeID
		want      datatype.Privilege
	}{
		{"AccessControl.ACL reads at Administer", 0, 0x001F, 0x0000, 5},
		{"GeneralCommissioning.Breadcrumb reads at View", 0, 0x0030, 0x0000, 1},
		{"an unlisted attribute the data model reads at Administer needs View", 0, 0x0030, 0x0005, 1},
		{"a plain cluster attribute reads at View", 0, plainClusterID, 0x0000, 1},
		{"a global attribute reads at View", 0, 0x0030, 0xFFFD, 1},
		{"unmounted cluster on a real endpoint needs View", 0, 0x0046, 0x0003, 1},
		{"unmounted endpoint needs View", 42, 0x001F, 0x0000, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := d.MinReadPrivilege(tt.endpoint, tt.cluster, tt.attribute); got != tt.want {
				t.Errorf("MinReadPrivilege(ep=%d, cluster=0x%04X, attr=0x%04X) = %d, want %d",
					tt.endpoint, tt.cluster, tt.attribute, got, tt.want)
			}
		})
	}
}

// noACLExtensions is the settings side of an ACL store of a test that keeps
// no Extension entry.
type noACLExtensions struct{}

func (noACLExtensions) GetSetting(context.Context, store.SettingKey) (value string, ok bool, err error) {
	return "", false, nil
}

func (noACLExtensions) SetSetting(context.Context, store.SettingKey, string) error { return nil }
