// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// The command responses of the cluster/core servers implement
// spec.ResponsePayload: each encodes itself in its element's field order
// and names its own response command, so the bridge writes and addresses
// every response through the one interface case (#121) and no
// per-type switch outside this package knows a core response. The bytes
// are the ones the bridge's switch wrote before.

// putErrorCodeResponse writes the shape the three GeneralCommissioning
// responses share: [0] enum8 ErrorCode, [1] string DebugText.
func putErrorCodeResponse(enc *tlv.Encoder, tag tlv.Tag, code gencommdef.CommissioningErrorEnum, debug string) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(code))
	enc.PutUTF8(tlv.ContextTag(1), debug)
	_ = enc.EndContainer()
}

// EncodeTLV implements spec.Encodable.
func (r ArmFailSafeResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	putErrorCodeResponse(enc, tag, r.ErrorCode, r.DebugText)
}

// ResponseCommand implements spec.ResponsePayload.
func (ArmFailSafeResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return gencommdef.ClusterID, gencommdef.CmdArmFailSafeResponse
}

// EncodeTLV implements spec.Encodable.
func (r SetRegulatoryConfigResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	putErrorCodeResponse(enc, tag, r.ErrorCode, r.DebugText)
}

// ResponseCommand implements spec.ResponsePayload.
func (SetRegulatoryConfigResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return gencommdef.ClusterID, gencommdef.CmdSetRegulatoryConfigResponse
}

// EncodeTLV implements spec.Encodable.
func (r CommissioningCompleteResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	putErrorCodeResponse(enc, tag, r.ErrorCode, r.DebugText)
}

// ResponseCommand implements spec.ResponsePayload.
func (CommissioningCompleteResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return gencommdef.ClusterID, gencommdef.CmdCommissioningCompleteResponse
}

// EncodeTLV implements spec.Encodable: [0] AttestationElements,
// [1] AttestationSignature.
func (r AttestationResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutOctets(tlv.ContextTag(0), r.AttestationElements)
	enc.PutOctets(tlv.ContextTag(1), r.AttestationSignature)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (AttestationResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return opcredsdef.ClusterID, opcredsdef.CmdAttestationResponse
}

// EncodeTLV implements spec.Encodable: [0] Certificate.
func (r CertificateChainResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutOctets(tlv.ContextTag(0), r.Certificate)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (CertificateChainResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return opcredsdef.ClusterID, opcredsdef.CmdCertificateChainResponse
}

// EncodeTLV implements spec.Encodable: [0] NOCSRElements,
// [1] AttestationSignature.
func (r CSRResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutOctets(tlv.ContextTag(0), r.NOCSRElements)
	enc.PutOctets(tlv.ContextTag(1), r.AttestationSignature)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (CSRResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return opcredsdef.ClusterID, opcredsdef.CmdCsrResponse
}

// EncodeTLV implements spec.Encodable: [0] StatusCode, [1] FabricIndex
// (optional, left out at 0), [2] DebugText (optional, left out empty).
func (r NOCResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(r.StatusCode))
	if r.FabricIndex != 0 {
		enc.PutUint(tlv.ContextTag(1), uint64(r.FabricIndex))
	}
	if r.DebugText != "" {
		enc.PutUTF8(tlv.ContextTag(2), r.DebugText)
	}
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (NOCResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return opcredsdef.ClusterID, opcredsdef.CmdNocResponse
}

// EncodeTLV implements spec.Encodable: [0] FabricIndex,
// [1] FabricBindingVersion, [2] Signature.
func (r SignVidVerificationResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(r.FabricIndex))
	enc.PutUint(tlv.ContextTag(1), uint64(r.FabricBindingVersion))
	enc.PutOctets(tlv.ContextTag(2), r.Signature)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (SignVidVerificationResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return opcredsdef.ClusterID, opcredsdef.CmdSignVidVerificationResponse
}

// EncodeTLV implements spec.Encodable: [0] GroupKeySetStruct GroupKeySet.
func (r KeySetReadResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	encodeReadKeySet(enc, tlv.ContextTag(0), r.GroupKeySet)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (KeySetReadResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return gkmdef.ClusterID, gkmdef.CmdKeySetReadResponse
}

// encodeReadKeySet writes a GroupKeySetStruct as KeySetReadResponse
// carries it: the epoch keys are always null — they never leave the node
// — an unused slot's start time is null, and GroupKeyMulticastPolicy
// (field 8) is reported while the model defines it. Mirrors matter.js
// GroupKeyManagementServer.ts:keySetRead and the field order of
// group-key-management.element.ts GroupKeySetStruct.
func encodeReadKeySet(enc *tlv.Encoder, tag tlv.Tag, gks GroupKeySetStruct) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(gks.GroupKeySetID))
	enc.PutUint(tlv.ContextTag(1), uint64(gks.GroupKeySecurityPolicy))
	enc.PutNull(tlv.ContextTag(2))
	enc.PutUint(tlv.ContextTag(3), gks.EpochStartTime0)
	enc.PutNull(tlv.ContextTag(4))
	putNullableEpoch(enc, tlv.ContextTag(5), gks.EpochStartTime1)
	enc.PutNull(tlv.ContextTag(6))
	putNullableEpoch(enc, tlv.ContextTag(7), gks.EpochStartTime2)
	enc.PutUint(tlv.ContextTag(8), uint64(gks.GroupKeyMulticastPolicy))
	_ = enc.EndContainer()
}

// putNullableEpoch writes an epoch-us start time, or null for the zero
// value that stands for an unused slot.
func putNullableEpoch(enc *tlv.Encoder, tag tlv.Tag, v uint64) {
	if v == 0 {
		enc.PutNull(tag)
		return
	}
	enc.PutUint(tag, v)
}

// EncodeTLV implements spec.Encodable: [0] list<uint16> GroupKeySetIDs.
func (r KeySetReadAllIndicesResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.StartArray(tlv.ContextTag(0))
	for _, id := range r.GroupKeySetIDs {
		enc.PutUint(tlv.AnonymousTag(), uint64(id))
	}
	_ = enc.EndContainer()
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (KeySetReadAllIndicesResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return gkmdef.ClusterID, gkmdef.CmdKeySetReadAllIndicesResponse
}

// EncodeTLV implements spec.Encodable: [0] GroupId, [1] Endpoints.
func (r LeaveGroupResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(r.GroupID))
	enc.StartArray(tlv.ContextTag(1))
	for _, ep := range r.Endpoints {
		enc.PutUint(tlv.AnonymousTag(), uint64(ep))
	}
	_ = enc.EndContainer()
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (LeaveGroupResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return groupcastdef.ClusterID, groupcastdef.CmdLeaveGroupResponse
}

// putStatusGroup writes the Status / GroupId pair that opens the Groups
// responses (groups.element.ts field order).
func putStatusGroup(enc *tlv.Encoder, status im.StatusCode, group datatype.GroupID) {
	enc.PutUint(tlv.ContextTag(0), uint64(status))
	enc.PutUint(tlv.ContextTag(1), uint64(group))
}

// EncodeTLV implements spec.Encodable: [0] Status, [1] GroupId.
func (r AddGroupResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	putStatusGroup(enc, r.Status, r.GroupID)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (AddGroupResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return groupsdef.ClusterID, groupsdef.CmdAddGroupResponse
}

// EncodeTLV implements spec.Encodable: [0] Status, [1] GroupId,
// [2] GroupName.
func (r ViewGroupResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	putStatusGroup(enc, r.Status, r.GroupID)
	enc.PutUTF8(tlv.ContextTag(2), r.GroupName)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (ViewGroupResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return groupsdef.ClusterID, groupsdef.CmdViewGroupResponse
}

// EncodeTLV implements spec.Encodable: [0] Capacity — nullable on the
// wire, always a value here, as in matter.js — and [1] GroupList.
func (r GetGroupMembershipResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(r.Capacity))
	enc.StartArray(tlv.ContextTag(1))
	for _, id := range r.GroupList {
		enc.PutUint(tlv.AnonymousTag(), uint64(id))
	}
	_ = enc.EndContainer()
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (GetGroupMembershipResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return groupsdef.ClusterID, groupsdef.CmdGetGroupMembershipResponse
}

// EncodeTLV implements spec.Encodable: [0] Status, [1] GroupId.
func (r RemoveGroupResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	putStatusGroup(enc, r.Status, r.GroupID)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (RemoveGroupResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return groupsdef.ClusterID, groupsdef.CmdRemoveGroupResponse
}

// EncodeTLV implements spec.Encodable: [0] Status, [1] GroupId,
// [2] SceneId.
func (r SceneStatusResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	putStatusGroup(enc, r.Status, r.GroupID)
	enc.PutUint(tlv.ContextTag(2), uint64(r.SceneID))
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload: the response of the
// command r answers (AddScene, RemoveScene and StoreScene share the
// shape), whose id is the request's.
func (r SceneStatusResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return scenesdef.ClusterID, r.Command
}

// EncodeTLV implements spec.Encodable: [0] Status, [1] GroupId,
// [2] SceneId, and on success [3] TransitionTime, [4] SceneName,
// [5] ExtensionFieldSets.
func (r ViewSceneResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	putStatusGroup(enc, r.Status, r.GroupID)
	enc.PutUint(tlv.ContextTag(2), uint64(r.SceneID))
	if r.Status == im.StatusSuccess {
		enc.PutUint(tlv.ContextTag(3), uint64(r.TransitionTime))
		enc.PutUTF8(tlv.ContextTag(4), r.SceneName)
		enc.StartArray(tlv.ContextTag(5))
		encodeExtensionFieldSets(enc, r.ExtensionFieldSets)
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (ViewSceneResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return scenesdef.ClusterID, scenesdef.CmdViewSceneResponse
}

// encodeExtensionFieldSets writes sets as the elements of an
// ExtensionFieldSetStruct list; the caller opens and closes the array.
// The signed variants of an attribute value pair (tags 2, 4, 6, 8) carry
// the value's raw bits in Unsigned, as the decoder keeps them; they go out
// as a signed integer (R2-P6-wire-0449).
func encodeExtensionFieldSets(enc *tlv.Encoder, sets []ExtensionFieldSet) {
	for _, s := range sets {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutUint(tlv.ContextTag(0), uint64(s.ClusterID))
		enc.StartArray(tlv.ContextTag(1))
		for _, p := range s.AttributeValueList {
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutUint(tlv.ContextTag(0), uint64(p.AttributeID))
			if p.Tag >= 2 && p.Tag%2 == 0 {
				enc.PutInt(tlv.ContextTag(p.Tag), int64(p.Unsigned)) //nolint:gosec // the raw bits
			} else {
				enc.PutUint(tlv.ContextTag(p.Tag), p.Unsigned)
			}
			_ = enc.EndContainer()
		}
		_ = enc.EndContainer()
		_ = enc.EndContainer()
	}
}

// EncodeTLV implements spec.Encodable: [0] Status, [1] GroupId.
func (r RemoveAllScenesResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	putStatusGroup(enc, r.Status, r.GroupID)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (RemoveAllScenesResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return scenesdef.ClusterID, scenesdef.CmdRemoveAllScenesResponse
}

// EncodeTLV implements spec.Encodable: [0] Status, [1] Capacity (null
// when nil), [2] GroupId, [3] SceneList when HasList.
func (r GetSceneMembershipResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(r.Status))
	if r.Capacity == nil {
		enc.PutNull(tlv.ContextTag(1))
	} else {
		enc.PutUint(tlv.ContextTag(1), uint64(*r.Capacity))
	}
	enc.PutUint(tlv.ContextTag(2), uint64(r.GroupID))
	if r.HasList {
		enc.StartArray(tlv.ContextTag(3))
		for _, id := range r.SceneList {
			enc.PutUint(tlv.AnonymousTag(), uint64(id))
		}
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (GetSceneMembershipResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return scenesdef.ClusterID, scenesdef.CmdGetSceneMembershipResponse
}

// EncodeTLV implements spec.Encodable: [0] Status, [1] GroupIdentifierFrom,
// [2] SceneIdentifierFrom.
func (r CopySceneResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	putStatusGroup(enc, r.Status, r.GroupFrom)
	enc.PutUint(tlv.ContextTag(2), uint64(r.SceneFrom))
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (CopySceneResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return scenesdef.ClusterID, scenesdef.CmdCopySceneResponse
}
