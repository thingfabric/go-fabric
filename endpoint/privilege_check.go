// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// ErrPrivilegeNotRequirement is the refusal of a server set whose
// cluster description states, in a [contract.ClusterDescription]'s ReadPrivilege,
// WritePrivilege or InvokePrivilege, a level an element cannot require:
// ProxyView, 0 or a value above Administer ([datatype.Privilege.IsRequirement]).
// The access check compares requirement levels by number, which is the
// grant set's chain over View, Operate, Manage and Administer only: a
// ProxyView requirement would be met by a ProxyView entry alone and shut
// out an Administer entry. The assembly refuses it for an endpoint's host
// surface, the bridge for the sets it mounts as they are
// (bridge.AttachRootClusters, AttachAggregatorClusters) and for every endpoint of
// a topology it installs.
var ErrPrivilegeNotRequirement = errors.New("endpoint: privilege is no requirement level (View 1, Operate 3, Manage 4 or Administer 5)")

// CheckRequirementPrivileges holds the ReadPrivilege, WritePrivilege,
// InvokePrivilege and EventAccess maps of every server's description to
// [datatype.Privilege.IsRequirement] and returns the first departure, in
// server order and then by element id: [ErrPrivilegeNotRequirement]
// wrapped with the cluster, the element and the value. Nil servers are
// skipped.
func CheckRequirementPrivileges(servers []contract.ClusterServer) error {
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		d := srv.MatterDescribe()
		if err := checkPrivilegeMap(d.ID, "read of attribute", d.ReadPrivilege); err != nil {
			return err
		}
		if err := checkPrivilegeMap(d.ID, "write of attribute", d.WritePrivilege); err != nil {
			return err
		}
		if err := checkPrivilegeMap(d.ID, "invoke of command", d.InvokePrivilege); err != nil {
			return err
		}
		events := map[datatype.EventID]datatype.Privilege{}
		for id, a := range d.EventAccess {
			if a.ReadPrivilege != 0 { // zero states none
				events[id] = a.ReadPrivilege
			}
		}
		if err := checkPrivilegeMap(d.ID, "read of event", events); err != nil {
			return err
		}
	}
	return nil
}

func checkPrivilegeMap[K datatype.AttributeID | datatype.CommandID | datatype.EventID](cluster datatype.ClusterID, what string, m map[K]datatype.Privilege) error {
	for _, id := range slices.Sorted(maps.Keys(m)) {
		if p := m[id]; !p.IsRequirement() {
			return fmt.Errorf("%w: cluster 0x%04x: %s 0x%04x requires %d", ErrPrivilegeNotRequirement, uint32(cluster), what, uint32(id), uint8(p))
		}
	}
	return nil
}
