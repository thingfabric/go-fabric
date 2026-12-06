// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"errors"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acdef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	admincommdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// readCoreFields runs the bridge's fields reader over req's encoding, with
// an anonymous member the definition does not define in front of it.
func readCoreFields(t *testing.T, cluster datatype.ClusterID, cmd datatype.CommandID, req spec.Encodable) any {
	t.Helper()
	enc := tlv.NewEncoder()
	req.EncodeTLV(enc, tlv.AnonymousTag())
	body, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	// An anonymous member first: skipped, as the hand readers skipped it.
	raw := append([]byte{body[0], 0x04, 0xFF}, body[1:]...)
	dec := tlv.NewDecoder(raw)
	opener, err := dec.Next()
	if err != nil {
		t.Fatal(err)
	}
	v, err := commandFieldsReader(im.ConcreteCommandPath{Cluster: cluster, Command: cmd}, dec, opener)
	if err != nil {
		t.Fatalf("0x%04X/0x%02X: %v", cluster, cmd, err)
	}
	return v
}

// TestCoreRequestsDecodeByDefinition (O6): every request of the
// cluster/core servers but AddScene reaches its server as the generated
// request its definition decoded — no hand reader, no HandForm — the
// security clusters (AccessControl, OperationalCredentials,
// GroupKeyManagement) included. The cases are the hand readers' former
// cases: each field read, an optional field present and left out.
func TestCoreRequestsDecodeByDefinition(t *testing.T) {
	t.Parallel()
	key := make([]byte, 16)
	for _, c := range []struct {
		name    string
		cluster datatype.ClusterID
		cmd     datatype.CommandID
		req     spec.Encodable
	}{
		{"ArmFailSafe", gencommdef.ClusterID, gencommdef.CmdArmFailSafe, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 1234}},
		{"SetRegulatoryConfig", gencommdef.ClusterID, gencommdef.CmdSetRegulatoryConfig, gencommdef.SetRegulatoryConfigRequest{NewRegulatoryConfig: 2, CountryCode: "DE", Breadcrumb: 9999}},
		{"AttestationRequest", opcredsdef.ClusterID, opcredsdef.CmdAttestationRequest, opcredsdef.AttestationRequestRequest{AttestationNonce: make([]byte, 32)}},
		{"CertificateChainRequest", opcredsdef.ClusterID, opcredsdef.CmdCertificateChainRequest, opcredsdef.CertificateChainRequestRequest{CertificateType: 2}},
		{"CSRRequest", opcredsdef.ClusterID, opcredsdef.CmdCsrRequest, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32), IsForUpdateNoc: new(true)}},
		{"CSRRequest without IsForUpdateNOC", opcredsdef.ClusterID, opcredsdef.CmdCsrRequest, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}},
		{"AddNOC", opcredsdef.ClusterID, opcredsdef.CmdAddNoc, opcredsdef.AddNocRequest{NocValue: []byte{0xAA}, IcacValue: new([]byte{0xBB}), IpkValue: key, CaseAdminSubject: 0x0001_0203_0405_0607, AdminVendorId: 0xFFF1}},
		{"AddNOC without ICAC", opcredsdef.ClusterID, opcredsdef.CmdAddNoc, opcredsdef.AddNocRequest{NocValue: []byte{0xAA}, IpkValue: key, CaseAdminSubject: 1, AdminVendorId: 0xFFF1}},
		{"UpdateNOC", opcredsdef.ClusterID, opcredsdef.CmdUpdateNoc, opcredsdef.UpdateNocRequest{NocValue: []byte{0xBB}}},
		{"UpdateFabricLabel", opcredsdef.ClusterID, opcredsdef.CmdUpdateFabricLabel, opcredsdef.UpdateFabricLabelRequest{Label: "Mein Zuhause"}},
		{"RemoveFabric", opcredsdef.ClusterID, opcredsdef.CmdRemoveFabric, opcredsdef.RemoveFabricRequest{FabricIndex: 3}},
		{"AddTrustedRootCertificate", opcredsdef.ClusterID, opcredsdef.CmdAddTrustedRootCertificate, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: []byte{0xCC}}},
		{"SetVIDVerificationStatement", opcredsdef.ClusterID, opcredsdef.CmdSetVidVerificationStatement, opcredsdef.SetVidVerificationStatementRequest{VendorId: new(datatype.VendorID(0xFFF1)), VidVerificationStatement: new(make([]byte, 85))}},
		{"SignVIDVerificationRequest", opcredsdef.ClusterID, opcredsdef.CmdSignVidVerificationRequest, opcredsdef.SignVidVerificationRequestRequest{FabricIndex: 1, ClientChallenge: make([]byte, 32)}},
		{"OpenCommissioningWindow", admincommdef.ClusterID, admincommdef.CmdOpenCommissioningWindow, admincommdef.OpenCommissioningWindowRequest{CommissioningTimeout: 180, PakePasscodeVerifier: make([]byte, 97), Discriminator: 0xF00, Iterations: 1000, Salt: make([]byte, 16)}},
		{"ReviewFabricRestrictions", acdef.ClusterID, acdef.CmdReviewFabricRestrictions, acdef.ReviewFabricRestrictionsRequest{Arl: []acdef.CommissioningAccessRestrictionEntryStruct{}}},
		{"AddGroup", groupsdef.ClusterID, groupsdef.CmdAddGroup, groupsdef.AddGroupRequest{GroupId: 1, GroupName: "Kitchen"}},
		{"ViewGroup", groupsdef.ClusterID, groupsdef.CmdViewGroup, groupsdef.ViewGroupRequest{GroupId: 1}},
		{"GetGroupMembership", groupsdef.ClusterID, groupsdef.CmdGetGroupMembership, groupsdef.GetGroupMembershipRequest{GroupList: []datatype.GroupID{1, 2}}},
		{"RemoveGroup", groupsdef.ClusterID, groupsdef.CmdRemoveGroup, groupsdef.RemoveGroupRequest{GroupId: 1}},
		{"AddGroupIfIdentifying", groupsdef.ClusterID, groupsdef.CmdAddGroupIfIdentifying, groupsdef.AddGroupIfIdentifyingRequest{GroupId: 1, GroupName: "Hall"}},
		{"KeySetRead", gkmdef.ClusterID, gkmdef.CmdKeySetRead, gkmdef.KeySetReadRequest{GroupKeySetId: 7}},
		{"KeySetRemove", gkmdef.ClusterID, gkmdef.CmdKeySetRemove, gkmdef.KeySetRemoveRequest{GroupKeySetId: 7}},
		{"JoinGroup", groupcastdef.ClusterID, groupcastdef.CmdJoinGroup, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{1}, KeySetId: 1, Key: new(key), McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyEnum(1))}},
		{"LeaveGroup", groupcastdef.ClusterID, groupcastdef.CmdLeaveGroup, groupcastdef.LeaveGroupRequest{GroupId: 1, Endpoints: new([]datatype.EndpointNumber{1})}},
		{"LeaveGroup without endpoints", groupcastdef.ClusterID, groupcastdef.CmdLeaveGroup, groupcastdef.LeaveGroupRequest{GroupId: 1}},
		{"UpdateGroupKey", groupcastdef.ClusterID, groupcastdef.CmdUpdateGroupKey, groupcastdef.UpdateGroupKeyRequest{GroupId: 1, KeySetId: 2, Key: new(key)}},
		{"ConfigureAuxiliaryAcl", groupcastdef.ClusterID, groupcastdef.CmdConfigureAuxiliaryAcl, groupcastdef.ConfigureAuxiliaryAclRequest{GroupId: 1, UseAuxiliaryAcl: true}},
		{"GroupcastTesting", groupcastdef.ClusterID, groupcastdef.CmdGroupcastTesting, groupcastdef.GroupcastTestingRequest{TestOperation: 1, DurationSeconds: new(uint16(60))}},
		{"ViewScene", scenesdef.ClusterID, scenesdef.CmdViewScene, scenesdef.ViewSceneRequest{GroupId: 1, SceneId: 2}},
		{"RemoveScene", scenesdef.ClusterID, scenesdef.CmdRemoveScene, scenesdef.RemoveSceneRequest{GroupId: 1, SceneId: 2}},
		{"RemoveAllScenes", scenesdef.ClusterID, scenesdef.CmdRemoveAllScenes, scenesdef.RemoveAllScenesRequest{GroupId: 1}},
		{"StoreScene", scenesdef.ClusterID, scenesdef.CmdStoreScene, scenesdef.StoreSceneRequest{GroupId: 1, SceneId: 2}},
		{"RecallScene", scenesdef.ClusterID, scenesdef.CmdRecallScene, scenesdef.RecallSceneRequest{GroupId: 1, SceneId: 2, TransitionTime: new(spec.ValueOf[uint32](1500))}},
		{"RecallScene with a null transition", scenesdef.ClusterID, scenesdef.CmdRecallScene, scenesdef.RecallSceneRequest{GroupId: 1, SceneId: 2, TransitionTime: new(spec.NullOf[uint32]())}},
		{"GetSceneMembership", scenesdef.ClusterID, scenesdef.CmdGetSceneMembership, scenesdef.GetSceneMembershipRequest{GroupId: 1}},
		{"CopyScene", scenesdef.ClusterID, scenesdef.CmdCopyScene, scenesdef.CopySceneRequest{Mode: scenesdef.CopyModeCopyAllScenes, GroupIdentifierFrom: 1, SceneIdentifierFrom: 2, GroupIdentifierTo: 3, SceneIdentifierTo: 4}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := readCoreFields(t, c.cluster, c.cmd, c.req)
			if _, isHand := got.(specserver.HandForm); isHand {
				t.Fatalf("got a HandForm %+v, want the generated request", got)
			}
			if !reflect.DeepEqual(got, c.req) {
				t.Errorf("got %#v, want %#v", got, c.req)
			}
		})
	}
}

// TestCoreFieldlessRequestsDecodeToNil: a command without fields hands no
// payload on, as the hand readers drained it — CommissioningComplete,
// RemoveAllGroups, KeySetReadAllIndices, RevokeCommissioning.
func TestCoreFieldlessRequestsDecodeToNil(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		cluster datatype.ClusterID
		cmd     datatype.CommandID
	}{
		{gencommdef.ClusterID, gencommdef.CmdCommissioningComplete},
		{groupsdef.ClusterID, groupsdef.CmdRemoveAllGroups},
		{gkmdef.ClusterID, gkmdef.CmdKeySetReadAllIndices},
		{admincommdef.ClusterID, admincommdef.CmdRevokeCommissioning},
	} {
		if got := readCoreFields(t, c.cluster, c.cmd, gencommdef.CommissioningCompleteRequest{}); got != nil {
			t.Errorf("0x%04X/0x%02X: %#v, want nil", c.cluster, c.cmd, got)
		}
	}
}

// TestCoreRequestTruncatedIsMalformed: a fields container that ends early
// is a malformed request (no status), as the hand readers' read error was.
func TestCoreRequestTruncatedIsMalformed(t *testing.T) {
	t.Parallel()
	dec := tlv.NewDecoder([]byte{0x15, 0x24, 0x00})
	opener, err := dec.Next()
	if err != nil {
		t.Fatal(err)
	}
	_, err = commandFieldsReader(im.ConcreteCommandPath{Cluster: opcredsdef.ClusterID, Command: opcredsdef.CmdAddNoc}, dec, opener)
	if err == nil {
		t.Fatal("a truncated AddNOC decoded")
	}
	if sce, ok := errors.AsType[im.StatusCodeError](err); ok {
		t.Errorf("a truncated AddNOC answered status %v, want a malformed request", sce.MatterStatusCode())
	}
}
