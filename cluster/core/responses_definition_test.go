// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"testing"

	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/cluster/spec"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// TestCoreResponsesDecodeByTheirDefinitions: every response a
// cluster/core server answers names its response command
// (spec.ResponsePayload) and encodes what that command's generated
// definition decodes.
func TestCoreResponsesDecodeByTheirDefinitions(t *testing.T) {
	t.Parallel()
	start := uint64(7)
	for _, r := range []spec.ResponsePayload{
		gencommdef.ArmFailSafeResponse{ErrorCode: gencommdef.CommissioningErrorOk},
		gencommdef.SetRegulatoryConfigResponse{},
		gencommdef.CommissioningCompleteResponse{DebugText: "ok"},
		opcredsdef.AttestationResponse{AttestationElements: []byte{1}, AttestationSignature: make([]byte, 64)},
		opcredsdef.CertificateChainResponse{Certificate: []byte{1}},
		opcredsdef.CsrResponse{NocsrElements: []byte{1}, AttestationSignature: make([]byte, 64)},
		opcredsdef.NocResponse{StatusCode: opcredsdef.NodeOperationalCertStatusOk, FabricIndex: ptrTo(datatype.FabricIndex(1))},
		opcredsdef.SignVidVerificationResponse{FabricIndex: 1, FabricBindingVersion: 1, Signature: make([]byte, 64)},
		gkmdef.KeySetReadResponse{GroupKeySet: gkmdef.GroupKeySetStruct{GroupKeySetId: 1, EpochKey0: spec.NullOf[[]byte](), EpochStartTime0: spec.ValueOf(start), EpochKey1: spec.NullOf[[]byte](), EpochStartTime1: spec.NullOf[uint64](), EpochKey2: spec.NullOf[[]byte](), EpochStartTime2: spec.NullOf[uint64]()}},
		gkmdef.KeySetReadAllIndicesResponse{GroupKeySetIds: []uint16{0, 1}},
		groupsdef.AddGroupResponse{GroupId: 1},
		groupsdef.ViewGroupResponse{GroupId: 1, GroupName: "Kitchen"},
		groupsdef.GetGroupMembershipResponse{Capacity: spec.ValueOf(uint8(3)), GroupList: []datatype.GroupID{1}},
		groupsdef.RemoveGroupResponse{GroupId: 1},
		groupcastdef.LeaveGroupResponse{GroupId: 1, Endpoints: []datatype.EndpointNumber{1}},
		scenesdef.AddSceneResponse{GroupId: 1, SceneId: 2},
		scenesdef.RemoveSceneResponse{GroupId: 1, SceneId: 2},
		scenesdef.StoreSceneResponse{GroupId: 1, SceneId: 2},
		scenesdef.ViewSceneResponse{GroupId: 1, SceneId: 2, TransitionTime: ptrTo(uint32(0)), SceneName: ptrTo("evening"), ExtensionFieldSetStructs: &[]scenesdef.ExtensionFieldSetStruct{}},
		scenesdef.RemoveAllScenesResponse{GroupId: 1},
		scenesdef.GetSceneMembershipResponse{GroupId: 1, Capacity: spec.NullOf[uint8](), SceneList: &[]uint8{2}},
		scenesdef.CopySceneResponse{GroupIdentifierFrom: 1, SceneIdentifierFrom: 2},
	} {
		cluster, cmdID := r.ResponseCommand()
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(cluster)
		if def == nil {
			t.Fatalf("%T: cluster 0x%04X has no definition", r, cluster)
		}
		cmd := def.Command(cmdID, spec.Response)
		if cmd == nil {
			t.Fatalf("%T: %s has no response 0x%02X", r, def.Name, cmdID)
		}
		enc := tlv.NewEncoder()
		r.EncodeTLV(enc, tlv.AnonymousTag())
		raw, err := enc.Bytes()
		if err != nil {
			t.Fatalf("%T: %v", r, err)
		}
		dec := tlv.NewDecoder(raw)
		open, err := dec.Next()
		if err != nil {
			t.Fatal(err)
		}
		n, err := spec.ReadContainer(dec, open)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cmd.Decode(n); err != nil {
			t.Errorf("%T as %s.%s: %v", r, def.Name, cmd.Name, err)
		}
	}
}
