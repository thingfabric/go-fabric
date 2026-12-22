// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
)

// Groups cluster (0x0004) identifiers: the generated definition's
// (cluster/spec/groups, ADR 0013, from matter.js groups.element.ts). The
// attribute and command lists, FeatureMap, ClusterRevision, the invoke
// privileges and the statuses of a refused write come from it as well. The
// requests keep the bridge's hand-written decoders into the request
// structs below (notes/parity/by_design.md BD-Matter-Groups-HandDecoders);
// the group table is the groups.Manager's.
const (
	groupsAttrNameSupport = groupsdef.AttrNameSupport

	groupsCmdAddGroup              = groupsdef.CmdAddGroup
	groupsCmdViewGroup             = groupsdef.CmdViewGroup
	groupsCmdGetGroupMembership    = groupsdef.CmdGetGroupMembership
	groupsCmdRemoveGroup           = groupsdef.CmdRemoveGroup
	groupsCmdRemoveAllGroups       = groupsdef.CmdRemoveAllGroups
	groupsCmdAddGroupIfIdentifying = groupsdef.CmdAddGroupIfIdentifying

	// groupsNameSupportGroupNames is NameSupportBitmap bit 7 (GroupNames).
	groupsNameSupportGroupNames = uint8(groupsdef.NameSupportGroupNames)
	// groupsFeatureGroupNames is FeatureMap bit 0 (GN).
	groupsFeatureGroupNames = uint32(groupsdef.FeatureGroupNames)
	// groupsMaxNameLength is GroupName's "max 16" constraint.
	groupsMaxNameLength = 16
	// groupsCapacityBase is the 0xFE matter.js reports Capacity against.
	groupsCapacityBase = 0xFE
)

// AddGroupResponse is Groups AddGroupResponse (Matter §1.3.7.7).
type AddGroupResponse struct {
	Status  contract.Status
	GroupID datatype.GroupID
}

// ViewGroupResponse is Groups ViewGroupResponse (Matter §1.3.7.8).
type ViewGroupResponse struct {
	Status    contract.Status
	GroupID   datatype.GroupID
	GroupName string
}

// GetGroupMembershipResponse is Groups GetGroupMembershipResponse (Matter
// §1.3.7.9). Capacity is nullable on the wire; this server always reports
// a value, as matter.js does.
type GetGroupMembershipResponse struct {
	Capacity  uint8
	GroupList []datatype.GroupID
}

// RemoveGroupResponse is Groups RemoveGroupResponse (Matter §1.3.7.10).
type RemoveGroupResponse struct {
	Status  contract.Status
	GroupID datatype.GroupID
}

// A Groups command answers with a status (spec.Errorf) when matter.js
// throws a StatusResponseError instead of returning a response.

// Groups is the Groups cluster server of one endpoint. Group membership is
// stack state kept by a [groups.Manager] shared by every endpoint and by
// GroupKeyManagement; this server only reads and changes it for its own
// endpoint, so a fresh instance per dispatch serves as well as a long-lived
// one.
//
// Mirrors matter.js packages/node/src/behaviors/groups/GroupsServer.ts,
// which enables the GroupNames feature by default and keeps membership in
// the root's GroupKeyManagementServer (addEndpointForGroup /
// removeEndpoint). Groupcast adoption (Groups cluster rev 5 INVALID_IN_STATE
// paths) is inert there with the default GroupKeyManagementServer and is
// not modelled here.
type Groups struct {
	endpoint     datatype.EndpointNumber
	groups       *groups.Manager
	identifyTime func(context.Context) uint16
	// scenes is the endpoint's scene table, whose scenes of a removed
	// group go with it (matter.js GroupsServer → ScenesManagementServer
	// removeScenesForGroupOnFabric / removeScenesForAllGroupsForFabric).
	scenes *ScenesState
}

// SetScenes ties the endpoint's scene table to its groups: removing a group
// removes the fabric's scenes of that group.
func (s *Groups) SetScenes(st *ScenesState) { s.scenes = st }

// GroupsConfig is a Groups server's configuration.
type GroupsConfig struct {
	// Endpoint is the endpoint the server serves.
	Endpoint datatype.EndpointNumber
	// Manager is the node's group manager; required.
	Manager *groups.Manager
	// IdentifyTime reports the endpoint's Identify.IdentifyTime; nil is
	// never identifying. ctx is the AddGroupIfIdentifying command's, with
	// its cancellation.
	IdentifyTime func(ctx context.Context) uint16
}

// NewGroups returns the Groups server of cfg.Endpoint.
func NewGroups(cfg GroupsConfig) (*Groups, error) {
	if cfg.Manager == nil {
		return nil, errors.New("core: Groups: group manager is required")
	}
	return &Groups{endpoint: cfg.Endpoint, groups: cfg.Manager, identifyTime: cfg.IdentifyTime}, nil
}

// groupsInst is the definition bound to GN, the feature the default
// GroupsServer enables.
var groupsInst = mustInstance(groupsdef.Definition, specserver.Selection{Features: groupsFeatureGroupNames})

// Compile-time assertions.
var (
	_ contract.ClusterServer = (*Groups)(nil)
)

// MatterRead implements [contract.ClusterServer].
func (s *Groups) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case groupsAttrNameSupport:
		// GroupsServer.initialize: nameSupport.groupNames follows the
		// GroupNames feature, which the default server enables.
		return groupsNameSupportGroupNames, true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return groupsInst.ReadGlobal(attrID)
	case spec.AttrAcceptedCommandList:
		return s.MatterDescribe().AcceptedCommands, true
	case spec.AttrGeneratedCommandList:
		return s.MatterDescribe().GeneratedCommands, true
	case spec.AttrAttributeList:
		return append(
			groupsInst.MatterDescribe().Attributes,
			spec.AttrGeneratedCommandList,
			spec.AttrAcceptedCommandList,
			spec.AttrAttributeList,
			spec.AttrFeatureMap,
			spec.AttrClusterRevision,
		), true
	}
	return nil, false
}

// MatterWrite implements [contract.ClusterServer]: Groups has no writable
// attribute.
func (s *Groups) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := groupsInst.ValidateWrite(attrID, value, nil)
	return nil, refusedWrite(fmt.Errorf("core: Groups attribute 0x%04X is read-only", attrID), err)
}

// MatterDescribe implements [contract.ClusterServer].
func (s *Groups) MatterDescribe() contract.ClusterDescription {
	d := groupsInst.MatterDescribe()
	d.ID = groupsdef.ClusterID
	d.Reportable = []datatype.AttributeID{groupsAttrNameSupport}
	return d
}

// MatterInvoke implements [contract.ClusterServer]. Every command is
// fabric-scoped; without an accessing fabric it answers UnsupportedAccess,
// the status matter.js's invoke path gives a fabric-scoped command on a
// session without one.
func (s *Groups) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	if fabric == 0 {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: Groups: command requires an accessing fabric")
	}
	switch cmdID {
	case groupsCmdAddGroup:
		req, ok := specserver.RequestOf[groupsdef.AddGroupRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "core: Groups: AddGroupRequest expected, got %T", fields)
		}
		return s.addGroup(ctx, fabric, req.GroupId, req.GroupName)
	case groupsCmdViewGroup:
		req, ok := specserver.RequestOf[groupsdef.ViewGroupRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "core: Groups: ViewGroupRequest expected, got %T", fields)
		}
		return s.viewGroup(ctx, fabric, req.GroupId)
	case groupsCmdGetGroupMembership:
		req, ok := specserver.RequestOf[groupsdef.GetGroupMembershipRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "core: Groups: GetGroupMembershipRequest expected, got %T", fields)
		}
		return s.getGroupMembership(ctx, fabric, req.GroupList)
	case groupsCmdRemoveGroup:
		req, ok := specserver.RequestOf[groupsdef.RemoveGroupRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "core: Groups: RemoveGroupRequest expected, got %T", fields)
		}
		return s.removeGroup(ctx, fabric, req.GroupId)
	case groupsCmdRemoveAllGroups:
		return s.removeAllGroups(ctx, fabric)
	case groupsCmdAddGroupIfIdentifying:
		req, ok := specserver.RequestOf[groupsdef.AddGroupIfIdentifyingRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "core: Groups: AddGroupIfIdentifyingRequest expected, got %T", fields)
		}
		return s.addGroupIfIdentifying(ctx, fabric, req.GroupId, req.GroupName)
	}
	return nil, im.UnsupportedCommandf("core: Groups command 0x%02X not supported", cmdID)
}

// nameLength is the length matter.js checks GroupName against: its UTF-8
// bytes. Mirrors matter.js packages/node/src/behaviors/groups/GroupsServer.ts:101
// at effbe2151 (`Bytes.utf8Length(groupName) > 16`, #4995; a JS string
// length, UTF-16 code units, before).
func nameLength(name string) int { return spec.StringLength(name) }

// addGroup mirrors GroupsServer.addGroup: GroupId 0 and a name longer than
// 16 answer ConstraintError in the response (the server relaxes the model
// constraints so it can), a group without a GroupKeyMap entry
// UnsupportedAccess, a fabric at MaxGroupsPerFabric ResourceExhausted.
func (s *Groups) addGroup(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID, name string) (any, error) {
	if groupID < 1 || nameLength(name) > groupsMaxNameLength {
		return AddGroupResponse{Status: contract.StatusConstraintError, GroupID: groupID}, nil
	}
	mapped, err := s.groups.HasKeyMapping(ctx, fabric, groupID)
	if err != nil {
		return nil, fmt.Errorf("core: Groups.AddGroup: %w", err)
	}
	if !mapped {
		return AddGroupResponse{Status: contract.StatusUnsupportedAccess, GroupID: groupID}, nil
	}
	if err := s.groups.AddEndpointForGroup(ctx, fabric, groupID, s.endpoint, &name); err != nil {
		if errors.Is(err, groups.ErrResourceExhausted) {
			return AddGroupResponse{Status: contract.StatusResourceExhausted, GroupID: groupID}, nil
		}
		return nil, fmt.Errorf("core: Groups.AddGroup: %w", err)
	}
	return AddGroupResponse{Status: contract.StatusSuccess, GroupID: groupID}, nil
}

// viewGroup mirrors GroupsServer.viewGroup: a group without a name (one
// Groupcast JoinGroup created) answers "" (GroupsServer.ts:148 at
// effbe2151, groupEntry.groupName ?? "").
func (s *Groups) viewGroup(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID) (any, error) {
	if groupID < 1 {
		return ViewGroupResponse{Status: contract.StatusConstraintError, GroupID: groupID}, nil
	}
	table, err := s.groups.GroupTable(ctx, fabric)
	if err != nil {
		return nil, fmt.Errorf("core: Groups.ViewGroup: %w", err)
	}
	for _, e := range table {
		if e.GroupID == groupID && slices.Contains(e.Endpoints, s.endpoint) {
			var name string
			if e.GroupName != nil {
				name = *e.GroupName
			}
			return ViewGroupResponse{Status: contract.StatusSuccess, GroupID: groupID, GroupName: name}, nil
		}
	}
	return ViewGroupResponse{Status: contract.StatusNotFound, GroupID: groupID}, nil
}

// getGroupMembership mirrors GroupsServer.getGroupMembership: an empty
// GroupList asks for every group of the endpoint, a non-empty one for the
// listed groups the endpoint is in (in request order); Capacity is 0xFE
// minus the endpoint's group count. A listed group id 0 violates the
// model's "all[min 1]" constraint, which this command keeps.
func (s *Groups) getGroupMembership(ctx context.Context, fabric datatype.FabricIndex, list []datatype.GroupID) (any, error) {
	if slices.Contains(list, 0) {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: Groups: GetGroupMembership: GroupList entries must be at least 1")
	}
	table, err := s.groups.GroupTable(ctx, fabric)
	if err != nil {
		return nil, fmt.Errorf("core: Groups.GetGroupMembership: %w", err)
	}
	member := make([]datatype.GroupID, 0, len(table))
	for _, e := range table {
		if slices.Contains(e.Endpoints, s.endpoint) {
			member = append(member, e.GroupID)
		}
	}
	capacity := uint8(groupsCapacityBase - min(len(member), groupsCapacityBase)) //nolint:gosec // bounded to 0..0xFE
	if len(list) == 0 {
		return GetGroupMembershipResponse{Capacity: capacity, GroupList: member}, nil
	}
	filtered := make([]datatype.GroupID, 0, len(list))
	for _, gid := range list {
		if slices.Contains(member, gid) {
			filtered = append(filtered, gid)
		}
	}
	return GetGroupMembershipResponse{Capacity: capacity, GroupList: filtered}, nil
}

// removeGroup mirrors GroupsServer.removeGroup. The scenes of the group go
// with it (removeScenesForGroupOnFabric) when a ScenesManagement server is
// attached.
func (s *Groups) removeGroup(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID) (any, error) {
	if groupID < 1 {
		return RemoveGroupResponse{Status: contract.StatusConstraintError, GroupID: groupID}, nil
	}
	existed, err := s.groups.RemoveEndpoint(ctx, fabric, s.endpoint, groupID, false)
	if err != nil {
		return nil, fmt.Errorf("core: Groups.RemoveGroup: %w", err)
	}
	if !existed {
		return RemoveGroupResponse{Status: contract.StatusNotFound, GroupID: groupID}, nil
	}
	if s.scenes != nil {
		_, err := s.scenes.removeScenesForGroup(ctx, false, fabric, groupID)
		s.scenes.logConsequence("the removal of a group's scenes", fabric, err)
	}
	return RemoveGroupResponse{Status: contract.StatusSuccess, GroupID: groupID}, nil
}

// removeAllGroups mirrors GroupsServer.removeAllGroups.
func (s *Groups) removeAllGroups(ctx context.Context, fabric datatype.FabricIndex) (any, error) {
	if _, err := s.groups.RemoveEndpoint(ctx, fabric, s.endpoint, 0, true); err != nil {
		return nil, fmt.Errorf("core: Groups.RemoveAllGroups: %w", err)
	}
	if s.scenes != nil {
		s.scenes.removeScenesForFabric(ctx, fabric)
	}
	return nil, nil
}

// addGroupIfIdentifying mirrors GroupsServer.addGroupIfIdentifying: while
// the endpoint identifies it adds the group and turns a non-success
// AddGroup status into the command's status; otherwise it does nothing and
// succeeds.
func (s *Groups) addGroupIfIdentifying(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID, name string) (any, error) {
	if s.identifyTime == nil || s.identifyTime(ctx) == 0 {
		return nil, nil
	}
	resp, err := s.addGroup(ctx, fabric, groupID, name)
	if err != nil {
		return nil, err
	}
	if r, ok := resp.(AddGroupResponse); ok && r.Status != contract.StatusSuccess {
		return nil, spec.Errorf(r.Status, "core: Groups: failed to add group %d", groupID)
	}
	return nil, nil
}
