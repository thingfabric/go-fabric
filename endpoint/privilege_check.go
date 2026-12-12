// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package endpoint

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// ErrPrivilegeNotRequirement is the refusal of an assembly whose host
// surface states, in a [contract.ClusterDescription]'s ReadPrivilege,
// WritePrivilege or InvokePrivilege, a level an element cannot require:
// ProxyView, 0 or a value above Administer ([datatype.Privilege.IsRequirement]).
// The access check compares requirement levels by number, which is the
// grant set's chain over View, Operate, Manage and Administer only: a
// ProxyView requirement would be met by a ProxyView entry alone and shut
// out an Administer entry (findings register F-db91886c-15).
var ErrPrivilegeNotRequirement = errors.New("endpoint: privilege is no requirement level (View 1, Operate 3, Manage 4 or Administer 5)")

// checkRequirementPrivileges holds every server's privilege maps to
// [datatype.Privilege.IsRequirement] and returns the first departure, in
// server order and then by element id, wrapping
// [ErrPrivilegeNotRequirement] with the key, the cluster, the element and
// the value.
func checkRequirementPrivileges(key string, servers []contract.ClusterServer) error {
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		d := srv.MatterDescribe()
		if err := checkPrivilegeMap(key, d.ID, "read of attribute", d.ReadPrivilege); err != nil {
			return err
		}
		if err := checkPrivilegeMap(key, d.ID, "write of attribute", d.WritePrivilege); err != nil {
			return err
		}
		if err := checkPrivilegeMap(key, d.ID, "invoke of command", d.InvokePrivilege); err != nil {
			return err
		}
	}
	return nil
}

func checkPrivilegeMap[K datatype.AttributeID | datatype.CommandID](key string, cluster datatype.ClusterID, what string, m map[K]datatype.Privilege) error {
	for _, id := range slices.Sorted(maps.Keys(m)) {
		if p := m[id]; !p.IsRequirement() {
			return fmt.Errorf("%w: %s: cluster 0x%04x: %s 0x%04x requires %d", ErrPrivilegeNotRequirement, key, uint32(cluster), what, uint32(id), uint8(p))
		}
	}
	return nil
}
