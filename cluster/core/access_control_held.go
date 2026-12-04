// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// The Go fields of the AccessControl write forms (the bridge decodes ACL
// and Extension writes into these types), so the dispatcher's check of a
// written value against the definition reads them (specserver.MapFields; owner
// decision 64). specserver.VerifyFieldMaps holds every mapping to its
// definition struct.
func init() {
	specserver.MapFields[AccessControlEntryStruct](acldef.AccessControlEntryStructDef, specserver.FieldMap{
		"Privilege": "Privilege", "AuthMode": "AuthMode", "Subjects": "Subjects", "Targets": "Targets",
		"AuxiliaryType": "AuxiliaryType", "FabricIndex": "FabricIndex",
	})
	specserver.MapFields[ACLTargetStruct](acldef.AccessControlTargetStructDef, specserver.FieldMap{
		"Cluster": "Cluster", "Endpoint": "Endpoint", "DeviceType": "DeviceType",
	})
	specserver.MapFields[AccessControlExtensionEntry](acldef.AccessControlExtensionStructDef, specserver.FieldMap{
		"Data": "Data", "FabricIndex": "FabricIndex",
	})
}
