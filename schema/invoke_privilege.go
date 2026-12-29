// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import "thingfabric.dev/go-fabric/datatype"

// InvokePrivilege returns the privilege a subject needs to invoke the
// command: the matter.js access level of the command, Operate when matter.js
// gives it none above the default. Mirrors matter.js
// AccessControl(command).limits.writeLevel (AccessControl.ts). The
// privilege is checked before the command is decoded, so a subject below it
// gets UNSUPPORTED_ACCESS rather than a field error.
// elevatedInvokePrivileges (invoke_access_gen.go) is generated from each
// request command's effective writePriv in parity/schema.json, every
// cluster of the snapshot.
func (p *VersionProfile) InvokePrivilege(clusterID datatype.ClusterID, commandID datatype.CommandID) datatype.Privilege {
	if priv, ok := p.facts().elevatedInvokePrivileges[clusterID][commandID]; ok {
		return priv
	}
	return datatype.PrivilegeOperate
}
