// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import "thingfabric.dev/go-fabric/datatype"

// The AccessControl attributes whose list values are never chunked.
// Mirrors matter.js packages/protocol/src/action/request/Write.ts:26-29 at
// effbe2151 (isAclOrExtensionPath: AccessControl 0x001F, Acl 0x0000,
// Extension 0x0001 — model/src/standard/elements/access-control.element.ts:20,
// :31, :35), the connectedhomeip #38263 exemption of Write.ts:162-173.
const (
	accessControlCluster   datatype.ClusterID   = 0x001F
	accessControlACL       datatype.AttributeID = 0x0000
	accessControlExtension datatype.AttributeID = 0x0001
)

// ListChunkedByDefault reports whether a client writes a list value of
// the attribute list-chunked — REPLACE-ALL with the empty list, then one
// append per element — by default: every attribute but AccessControl ACL
// and Extension (Write.ts:26-29 isAclOrExtensionPath, :162-173). Unicast
// (client/interaction) and group (groups) writes share it.
func ListChunkedByDefault(cluster datatype.ClusterID, attribute datatype.AttributeID) bool {
	return cluster != accessControlCluster || (attribute != accessControlACL && attribute != accessControlExtension)
}
