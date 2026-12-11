// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// fabricScope is the scope [Elements.MatterDescribe] states for attrID
// from the definition ([contract.ClusterDescription.FabricScopes]): an attribute whose access is fabric-scoped ("F") or
// fabric-sensitive ("S") declares Sensitive for "S" and, for a list of
// structs, the ids of the entry struct's fields marked FabricSensitive. A
// write-only attribute, one the definition does not hold and one without
// a fabric flag declare nothing.
//
// The dispatcher reads it for a cluster the module's schema snapshot does
// not hold and for a manufacturer-specific attribute ([spec.VendorPrefix]) on
// one it does; for a standard attribute of a standard cluster the
// snapshot's table is the answer, and a definition generated from the
// snapshot states the same scope.
func (i *Elements) fabricScope(attrID datatype.AttributeID) (contract.FabricScope, bool) {
	a := i.def.Attribute(attrID)
	if a == nil || !a.Access.Readable() || (a.Access.Fabric != spec.FabricScoped && a.Access.Fabric != spec.FabricSensitive) {
		return contract.FabricScope{}, false
	}
	scope := contract.FabricScope{Sensitive: a.Access.Fabric == spec.FabricSensitive}
	if e := a.Type.Entry; e != nil && e.Type.Struct != nil {
		for i := range e.Type.Struct.Fields {
			if f := &e.Type.Struct.Fields[i]; f.FabricSensitive {
				scope.Fields = append(scope.Fields, f.ID)
			}
		}
	}
	return scope, true
}
