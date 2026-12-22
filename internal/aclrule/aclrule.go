// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2023 Project CHIP Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

// Package aclrule is the access-control covering rule: whether an
// access-control entry's subjects name a requester, whether its targets
// cover an (endpoint, cluster) and which privileges its privilege grants.
// The device's access check (endpoint's TopologyDispatcher.CheckACL) and
// the controller's link operation (controller/link) both decide with it,
// so a controller's judgement that a grant covers a link cannot disagree
// with what a device of this module enforces.
package aclrule

import (
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// CASEGrant returns the privileges entry e grants a CASE requester —
// node id node with the CASE Authenticated Tags cats — on (endpoint,
// cluster): none unless e is a CASE entry whose subjects name the
// requester and whose targets cover the path ([SubjectMatches],
// [TargetMatches]), else [GrantedBy] e's privilege. Operational unicast
// sessions are CASE-authenticated; only CASE entries apply (Group =
// multicast, PASE = commissioning).
func CASEGrant(e contract.ACLEntry, node datatype.NodeID, cats []uint32, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, hasDeviceType func(datatype.DeviceTypeID) bool) Privileges {
	if e.AuthMode != datatype.AuthModeCASE {
		return 0
	}
	if !SubjectMatches(e.Subjects, node, cats) {
		return 0
	}
	if !TargetMatches(e.Targets, endpoint, cluster, hasDeviceType) {
		return 0
	}
	return GrantedBy(e.Privilege)
}

// SubjectMatches reports whether an ACL entry's Subjects list covers
// the requesting (subjectNodeID, subjectCATs). An empty list means
// "any subject on this fabric" (Matter §9.10.5.7).
//
// Mirrors connectedhomeip src/access/AccessControl.cpp:464-510 at 043d5633 —
// for each listed subject:
//   - operational node id (0x0000'0000'0000'0001..0xFFFF'FFEF'FFFF'FFFF):
//     match when the requester's node id equals it exactly.
//   - CAT (0xFFFF'FFFD'0000'0000..0xFFFF'FFFD'FFFF'FFFF): unpack to
//     identifier+version per CASEAuthTag.h:46-49 and match via
//     [matchesCATSubject] against the requester's CATs.
//
// A non-empty Subjects list that contains no covering entry denies the
// request even when the target+privilege would otherwise grant.
func SubjectMatches(subjects []uint64, subjectNodeID datatype.NodeID, subjectCATs []uint32) bool {
	if len(subjects) == 0 {
		return true
	}
	for _, s := range subjects {
		if isCASEAuthTagSubject(s) {
			if matchesCATSubject(uint32(s&kMaskCASEAuthTag), subjectCATs) {
				return true
			}
			continue
		}
		// Operational node id: exact match. A subject of another kind
		// under AuthMode=CASE (a group id, say) matches no one here and the
		// check goes on to the entry's other subjects and the other
		// entries. chip ends the whole check instead — its
		// VerifyOrReturnError(..., CHIP_ERROR_INCORRECT_STATE) at
		// src/access/AccessControl.cpp:475, :484, :493 (and :500-504 for
		// any other subject) at 043d5633 returns an error out of CheckACL,
		// so no later entry is consulted; the subject grants nothing in
		// either (R2-P6-doc-0445). The ACL write validation should never
		// store such an entry.
		if subjectNodeID != 0 && s == uint64(subjectNodeID) {
			return true
		}
	}
	return false
}

// Matter CASEAuthTag NodeID encoding (chip src/lib/core/NodeId.h:47-49 at 043d5633):
// node IDs 0xFFFF'FFFD'0000'0000..0xFFFF'FFFD'FFFF'FFFF are reserved as
// CASE Authenticated Tag subjects; the low 32 bits split into a 16-bit
// identifier (upper) and a 16-bit version (lower) — see
// src/lib/core/CASEAuthTag.h:32-34.
const (
	kMinCASEAuthTag    uint64 = 0xFFFFFFFD00000000
	kMaxCASEAuthTag    uint64 = 0xFFFFFFFDFFFFFFFF
	kMaskCASEAuthTag   uint64 = 0x00000000FFFFFFFF
	kCATIdentifierMask uint32 = 0xFFFF0000
	kCATVersionMask    uint32 = 0x0000FFFF
)

func isCASEAuthTagSubject(s uint64) bool {
	return s >= kMinCASEAuthTag && s <= kMaxCASEAuthTag
}

// matchesCATSubject reports whether any CAT in subjectCATs is granted by
// the entry's CAT subject. Mirrors
// connectedhomeip src/lib/core/CASEAuthTag.h:184-200 at 043d5633
// (CATValues::CheckSubjectAgainstCATs): identifiers must match exactly, the
// entry's version must not be 0, and the requester's version must be at
// least the entry's (so a v1 grant covers a v2-NOC holder but a v2 grant
// does not cover a v1-NOC holder). An entry of version 0 matches nobody:
// matter.js has no such rule and refuses the entry at the write only
// (BD-Matter-ACL-CATVersionZero).
func matchesCATSubject(entryCAT uint32, subjectCATs []uint32) bool {
	entryID := uint16(((entryCAT & kCATIdentifierMask) >> 16) & 0xFFFF)
	entryVer := uint16((entryCAT & kCATVersionMask) & 0xFFFF)
	if entryVer == 0 {
		return false
	}
	for _, sub := range subjectCATs {
		if sub == 0 {
			continue
		}
		subID := uint16(((sub & kCATIdentifierMask) >> 16) & 0xFFFF)
		subVer := uint16((sub & kCATVersionMask) & 0xFFFF)
		if subID != entryID {
			continue
		}
		if subVer >= entryVer {
			return true
		}
	}
	return false
}

// TargetMatches reports whether an ACL entry's target list covers
// (endpoint, cluster). An empty list means "all targets" (Matter §6.6.2.2).
// A DeviceType field restricts the target to endpoints hosting that
// device type — chip src/access/AccessControl.cpp:529-530 at 043d5633
// `IsDeviceTypeOnEndpoint(target.deviceType, requestPath.endpoint)`;
// hasDeviceType answers that for the requested endpoint and is asked only
// for a device-type-restricted target. A caller that cannot tell (an
// unknown endpoint) answers false, which conservatively fails the target.
func TargetMatches(targets []contract.ACLTarget, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, hasDeviceType func(datatype.DeviceTypeID) bool) bool {
	if len(targets) == 0 {
		return true
	}
	for _, t := range targets {
		if t.Cluster != nil && *t.Cluster != clusterID {
			continue
		}
		if t.Endpoint != nil && *t.Endpoint != endpoint {
			continue
		}
		if t.DeviceType != nil && !hasDeviceType(*t.DeviceType) {
			continue
		}
		return true
	}
	return false
}

// Privileges is the set of privileges an access check granted, one bit
// per privilege value (datatype.PrivilegeView … datatype.PrivilegeAdminister).
type Privileges uint8

// GrantedBy returns the privileges an entry of privilege p grants: each
// one the privileges it subsumes, as a set rather than a rank because
// ProxyView sits beside the hierarchy — it brings View, and Operate,
// Manage and Administer do not bring it (R2-P6-acl-0408; matter.js
// packages/protocol/src/interaction/FabricAccessControl.ts:148-173,
// #addGrantedPrivilege). An unknown value grants nothing.
func GrantedBy(p datatype.Privilege) Privileges {
	bit := func(q datatype.Privilege) Privileges { return 1 << q }
	switch p {
	case datatype.PrivilegeView:
		return bit(datatype.PrivilegeView)
	case datatype.PrivilegeProxyView:
		return bit(datatype.PrivilegeProxyView) | bit(datatype.PrivilegeView)
	case datatype.PrivilegeOperate:
		return bit(datatype.PrivilegeOperate) | bit(datatype.PrivilegeView)
	case datatype.PrivilegeManage:
		return bit(datatype.PrivilegeManage) | bit(datatype.PrivilegeOperate) | bit(datatype.PrivilegeView)
	case datatype.PrivilegeAdminister:
		return bit(datatype.PrivilegeAdminister) | bit(datatype.PrivilegeManage) | bit(datatype.PrivilegeOperate) | bit(datatype.PrivilegeView)
	default:
		return 0
	}
}

// Grants reports whether the set holds the required privilege. A
// requirement outside the five privileges is satisfied by nothing.
func (s Privileges) Grants(required datatype.Privilege) bool {
	return required.IsValid() && s&(1<<required) != 0
}
