// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import "thingfabric.dev/go-fabric/datatype"

// ACLEntry is one access control entry of a fabric's ACL, as a value the
// ports name: the fields of the AccessControl cluster's
// AccessControlEntryStruct (Matter §9.10.5), without their wire encoding
// and without the position a store keeps for it. It is role-neutral: a
// server that installs an entry, one that reports it, a source of
// auxiliary entries, the access check that reads a fabric's entries and a
// host that observes them name the same value; the stored row
// (store.ACLEntry) is the persistence's alone.
type ACLEntry struct {
	// FabricIndex is the fabric whose ACL holds the entry.
	FabricIndex datatype.FabricIndex
	// Privilege is the privilege the entry grants, one of the Matter
	// privileges: [datatype.PrivilegeView] 1, [datatype.PrivilegeProxyView] 2,
	// [datatype.PrivilegeOperate] 3, [datatype.PrivilegeManage] 4,
	// [datatype.PrivilegeAdminister] 5 — the representation
	// [ClusterDescription]'s privilege maps use.
	Privilege datatype.Privilege
	// AuthMode is the authentication the entry applies to:
	// [datatype.AuthModePASE], [datatype.AuthModeCASE] or
	// [datatype.AuthModeGroup]. It is the auth
	// mode a [Subject] carries, as connectedhomeip's access-control entry
	// and its subject descriptor share one AuthMode
	// (src/access/AccessControl.h:136, AccessControl.h:142 and
	// src/access/SubjectDescriptor.h:36 at 043d5633). [datatype.AuthModeNone]
	// and [datatype.AuthModeInternal] name no entry. The constants are the
	// wire values of AccessControlEntryAuthModeEnum (PASE 1, CASE 2,
	// Group 3): an entry carries the wire number as it is, and neither a
	// server nor a host converts it.
	AuthMode datatype.AuthMode
	// Subjects are the subject ids the entry grants — operational node
	// ids or CASE Authenticated Tags for [datatype.AuthModeCASE], group ids
	// for [datatype.AuthModeGroup].
	Subjects []uint64
	// Targets restrict the entry to clusters, endpoints or device types;
	// nil grants every cluster of every endpoint.
	Targets []ACLTarget
}

// ACLTarget is one entry of an [ACLEntry]'s Targets. Each field is
// optional: a nil field matches anything in that dimension.
type ACLTarget struct {
	Cluster    *datatype.ClusterID
	Endpoint   *datatype.EndpointNumber
	DeviceType *datatype.DeviceTypeID
}

// AdminEntrySource is the capability of an OperationalCredentials server
// the bridge connects on the root: AddNOC runs the registered callbacks
// with the default Administer entry it installed for CaseAdminSubject. A
// registration adds to the others and is removed only by its stop. With
// OperationalCredentials and AccessControl both served on the root, a
// server lacking it is refused and nothing is attached (fail closed).
type AdminEntrySource interface {
	OnAdminEntryInstalled(fn func(entry ACLEntry)) (stop func())
}

// AdminEntryReporter is the capability of an AccessControl server the
// bridge connects on the root: it reports the entry AddNOC installed as an
// ACL change (DataVersion and AccessControlEntryChanged), as matter.js's
// AccessControlServer does for the entry it adds on fabric creation, and
// settles what the fabric index owes before the new fabric uses it. With
// OperationalCredentials and AccessControl both served on the root, a
// server lacking it is refused and nothing is attached (fail closed).
type AdminEntryReporter interface {
	NotifyAdminEntryInstalled(entry ACLEntry)
}
