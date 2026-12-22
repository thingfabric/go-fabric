// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package datatype

// Privilege is a Matter access privilege, numbered as the wire enum
// AccessControlEntryPrivilegeEnum and matter.js's AccessLevel: View 1,
// ProxyView 2, Operate 3, Manage 4, Administer 5 (Mirrors matter.js
// packages/model/src/aspects/Access.ts:14-26 at effbe2151).
//
// What an entry grants is a set, not a rank by number: Administer brings
// Manage, Operate and View, Manage brings Operate and View, Operate brings
// View, and ProxyView brings View only and is brought by none
// (FabricAccessControl.ts:148-173, #addGrantedPrivilege). An element
// requires View, Operate, Manage or Administer, never the proxy level: the
// element privileges are V, O, M and A only (Access.ts:349-369, :384-389).
// The module compares requirement levels by number — the access check
// raises an element's requirement with max and caps it with min — and over
// View 1, Operate 3, Manage 4 and Administer 5 that order is the chain of
// the set above. ProxyView is no requirement level ([Privilege.IsRequirement]):
// one stated as a requirement would be met among entries by a ProxyView
// entry alone, never by an Administer entry, so the endpoint assembly
// refuses a cluster description that states one.
//
// It is the one privilege type of the module: an access control entry
// grants one, the generated schema tables and a cluster description raise
// an element's requirement to one, and the access check is asked for one.
type Privilege uint8

// The privileges.
const (
	// PrivilegeView reads (1).
	PrivilegeView Privilege = 1
	// PrivilegeProxyView reads as a proxy (2): it brings View and stands
	// beside the hierarchy — Operate, Manage and Administer do not bring it.
	// An access control entry may grant it.
	PrivilegeProxyView Privilege = 2
	// PrivilegeOperate writes and invokes what an operator may (3).
	PrivilegeOperate Privilege = 3
	// PrivilegeManage writes and invokes what configures the device (4).
	PrivilegeManage Privilege = 4
	// PrivilegeAdminister administers the node (5).
	PrivilegeAdminister Privilege = 5
)

// IsValid reports whether p is one of the five privileges, View through
// Administer: the values an access control entry may carry.
func (p Privilege) IsValid() bool { return p >= PrivilegeView && p <= PrivilegeAdminister }

// IsRequirement reports whether p is a level an element may require: View,
// Operate, Manage or Administer. ProxyView is a level an access control
// entry grants, never one an element requires (see [Privilege]), so it is
// valid but no requirement.
func (p Privilege) IsRequirement() bool {
	switch p {
	case PrivilegeView, PrivilegeOperate, PrivilegeManage, PrivilegeAdminister:
		return true
	default:
		return false
	}
}

// AuthMode is how a subject was authenticated. PASE 1, CASE 2 and Group 3
// are the wire enum AccessControlEntryAuthModeEnum (Mirrors matter.js
// packages/model/src/standard/elements/access-control.element.ts:159-164 at
// effbe2151); 0 is no authentication, as matter.js's AuthModeNone
// (packages/protocol/src/interaction/FabricAccessControl.ts:48-50).
// AuthModeInternal has no matter.js value: there the local actor is a
// session without a subject
// (packages/protocol/src/action/server/AccessControl.ts:203-209).
//
// It is the one auth mode type of the module: the subject of a request
// names one (contract.Subject), and an access control entry — stored or on the wire — names
// one of the three entry modes ([AuthMode.IsEntry]).
type AuthMode uint8

const (
	// AuthModeNone is the zero value: no subject. Every gate refuses it.
	AuthModeNone AuthMode = 0
	// AuthModePASE is a commissioning session (1). It carries the implicit
	// Administer privilege by its auth mode alone, whatever its fabric: an
	// AddNOC adopts the session onto the new fabric and the grant stays —
	// connectedhomeip src/access/AccessControl.cpp:434-440 at 043d5633
	// (authMode kPase grants Administer).
	AuthModePASE AuthMode = 1
	// AuthModeCASE is an operational session (2): the peer's operational
	// node id and CASE Authenticated Tags come from its NOC.
	AuthModeCASE AuthMode = 2
	// AuthModeGroup is a group message (3): only Group access control
	// entries apply, and their subject is the group id.
	AuthModeGroup AuthMode = 3
	// AuthModeInternal is the node itself — a local actor, not a peer: a
	// host's own read of its servers, a server's read of a sibling. It sees
	// every fabric's entries whole and is never asked of access control;
	// the Interaction Model gates, which serve peers, refuse it. It is
	// matter.js's LocalActorSession, which carries no subject and bypasses
	// access control (packages/protocol/src/action/server/AccessControl.ts:203-209
	// at effbe2151), and connectedhomeip's kInternalDeviceAccess
	// (src/access/AuthMode.h:28-35 at 043d5633).
	//
	// It is no wire value: 0xFF is the top of the enum's eight bits, the
	// value farthest from the wire values, which count up from 1; it is
	// go-fabric's own choice, matter.js names none. [AuthMode.IsEntry] is
	// false for it — an access control entry written, stored or supplied
	// with it is refused or read as naming no auth mode.
	AuthModeInternal AuthMode = 0xFF
)

// IsEntry reports whether m is an auth mode an access control entry carries:
// PASE, CASE or Group. AuthModeNone and AuthModeInternal name no entry.
func (m AuthMode) IsEntry() bool { return m >= AuthModePASE && m <= AuthModeGroup }

// String returns the auth mode's name.
func (m AuthMode) String() string {
	switch m {
	case AuthModeNone:
		return "none"
	case AuthModeInternal:
		return "internal"
	case AuthModePASE:
		return "PASE"
	case AuthModeCASE:
		return "CASE"
	case AuthModeGroup:
		return "group"
	default:
		return "unknown"
	}
}
