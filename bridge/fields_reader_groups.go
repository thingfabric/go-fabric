// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"fmt"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// Groups (0x0004) command payloads (Matter §1.3.7, groups.element.ts).
// GroupsServer relaxes the model's "min 1" GroupId and "max 16" GroupName
// constraints on the requests so the server answers them with a
// ConstraintError status in its response; the decoders therefore accept
// any uint16 group id and any name, and leave the checks to
// [mattercore.Groups].

// groupCommandFieldsReader decodes the Groups (0x0004) and
// GroupKeyManagement (0x003F) command payloads; ok is false for a command
// it does not know, which the caller then salvages generically.
func groupCommandFieldsReader(path im.ConcreteCommandPath, dec *tlv.Decoder) (fields any, ok bool, err error) {
	switch {
	case path.Cluster == mattercore.GroupsClusterID && path.Command == 0x00:
		fields, err = decodeAddGroupRequest(dec)
	case path.Cluster == mattercore.GroupsClusterID && path.Command == 0x01:
		fields, err = decodeViewGroupRequest(dec)
	case path.Cluster == mattercore.GroupsClusterID && path.Command == 0x02:
		fields, err = decodeGetGroupMembershipRequest(dec)
	case path.Cluster == mattercore.GroupsClusterID && path.Command == 0x03:
		fields, err = decodeRemoveGroupRequest(dec)
	case path.Cluster == mattercore.GroupsClusterID && path.Command == 0x04: // RemoveAllGroups carries no fields
		err = decodeKeySetReadAllIndicesRequest(dec)
	case path.Cluster == mattercore.GroupsClusterID && path.Command == 0x05:
		fields, err = decodeAddGroupIfIdentifyingRequest(dec)
	case path.Cluster == 0x003F && path.Command == 0x00:
		fields, err = decodeKeySetWriteByDefinition(dec)
	case path.Cluster == 0x003F && path.Command == 0x01:
		fields, err = decodeKeySetReadRequest(dec)
	case path.Cluster == 0x003F && path.Command == 0x03:
		fields, err = decodeKeySetRemoveRequest(dec)
	case path.Cluster == 0x003F && path.Command == 0x04:
		err = decodeKeySetReadAllIndicesRequest(dec)
	default:
		return nil, false, nil
	}
	return fields, true, err
}

// decodeGroupIDAndName reads AddGroup / AddGroupIfIdentifying:
// [0] group-id GroupId, [1] string GroupName. The request passed its
// definition's check (heldByDefinition): both are present and of their
// type (R2-P6-test-0811).
func decodeGroupIDAndName(dec *tlv.Decoder, cmd string) (groupID datatype.GroupID, name string, err error) {
	for {
		el, nerr := dec.Next()
		if nerr != nil {
			return 0, "", fmt.Errorf("%s: %w", cmd, nerr)
		}
		if el.IsEndContainer {
			return groupID, name, nil
		}
		if el.Tag.Kind == tlv.TagKindContext {
			switch el.Tag.Number {
			case 0:
				groupID = datatype.GroupID(el.Uint) //nolint:gosec // the definition held the width
			case 1:
				name = el.String
			}
		}
		if err := skipValue(dec, el); err != nil {
			return 0, "", fmt.Errorf("%s: %w", cmd, err)
		}
	}
}

func decodeAddGroupRequest(dec *tlv.Decoder) (mattercore.AddGroupRequest, error) {
	id, name, err := decodeGroupIDAndName(dec, "AddGroup")
	return mattercore.AddGroupRequest{GroupID: id, GroupName: name}, err
}

func decodeAddGroupIfIdentifyingRequest(dec *tlv.Decoder) (mattercore.AddGroupIfIdentifyingRequest, error) {
	id, name, err := decodeGroupIDAndName(dec, "AddGroupIfIdentifying")
	return mattercore.AddGroupIfIdentifyingRequest{GroupID: id, GroupName: name}, err
}

func decodeViewGroupRequest(dec *tlv.Decoder) (mattercore.ViewGroupRequest, error) {
	id, err := decodeSingleUint16Request(dec, "ViewGroup")
	return mattercore.ViewGroupRequest{GroupID: datatype.GroupID(id)}, err
}

func decodeRemoveGroupRequest(dec *tlv.Decoder) (mattercore.RemoveGroupRequest, error) {
	id, err := decodeSingleUint16Request(dec, "RemoveGroup")
	return mattercore.RemoveGroupRequest{GroupID: datatype.GroupID(id)}, err
}

// decodeGetGroupMembershipRequest reads GetGroupMembership:
// [0] list<group-id> GroupList (may be empty). The request passed its
// definition's check (heldByDefinition): the list is present and holds
// group ids (R2-P6-test-0811).
func decodeGetGroupMembershipRequest(dec *tlv.Decoder) (mattercore.GetGroupMembershipRequest, error) {
	const cmd = "GetGroupMembership"
	var req mattercore.GetGroupMembershipRequest
	for {
		el, err := dec.Next()
		if err != nil {
			return req, fmt.Errorf("%s: %w", cmd, err)
		}
		if el.IsEndContainer {
			return req, nil
		}
		if el.Tag.Kind != tlv.TagKindContext || el.Tag.Number != 0 || !el.IsContainer {
			if err := skipValue(dec, el); err != nil {
				return req, fmt.Errorf("%s: %w", cmd, err)
			}
			continue
		}
		req.GroupList = []datatype.GroupID{}
		for {
			item, err := dec.Next()
			if err != nil {
				return req, fmt.Errorf("%s: %w", cmd, err)
			}
			if item.IsEndContainer {
				break
			}
			req.GroupList = append(req.GroupList, datatype.GroupID(item.Uint)) //nolint:gosec // the definition held the width
		}
	}
}
