// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"maps"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// eventAccess is what the installed servers state of the access to their
// events ([contract.ClusterDescription].EventAccess), by location. It is
// taken when a server is installed, before it gets the emitter, so an emit —
// which may run under a lock of the server's — asks no server. What a
// server stated stays when it leaves, so its last events carry it; the next
// server of the cluster on that endpoint replaces it.
type eventAccess struct {
	mu sync.RWMutex
	at map[eventLocation]map[datatype.EventID]contract.EventAccess
}

// eventLocation is a cluster on an endpoint.
type eventLocation struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
}

// note takes what servers on endpoint state, in place of what a server of
// the same cluster stated there before.
func (a *eventAccess) note(endpoint datatype.EndpointNumber, servers ...contract.ClusterServer) {
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		d := srv.MatterDescribe()
		loc := eventLocation{endpoint, d.ID}
		a.mu.Lock()
		switch {
		case len(d.EventAccess) == 0:
			delete(a.at, loc)
		case a.at == nil:
			a.at = map[eventLocation]map[datatype.EventID]contract.EventAccess{loc: maps.Clone(d.EventAccess)}
		default:
			a.at[loc] = maps.Clone(d.EventAccess)
		}
		a.mu.Unlock()
	}
}

// of is what the server of cluster on endpoint stated of event, zero for
// nothing.
func (a *eventAccess) of(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID) contract.EventAccess {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.at[eventLocation{endpoint, cluster}][event]
}
