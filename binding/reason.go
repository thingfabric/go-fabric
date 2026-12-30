// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package binding

import (
	"fmt"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// The reasons a binding entry is dropped or waits: one for each log message of
// matter.js packages/node/src/behaviors/binding/BindingManager.ts at effbe2151,
// whose line stands beside it.
const (
	reasonNodeXorGroup        = "Binding entry has both a node and a group, or neither"                  // BindingManager.ts:245
	reasonGroupFabricUnknown  = "Group binding fabric unknown"                                           // BindingManager.ts:261
	reasonSelfNoEndpoint      = "Binding entry names no endpoint of this node"                           // BindingManager.ts:269
	reasonSelfNoServer        = "Binding entry names a cluster its endpoint of this node does not serve" // BindingManager.ts:277
	reasonClientNoEndpoint    = "Client binding entry missing endpoint"                                  // BindingManager.ts:283
	reasonGroupWaitsForKey    = "Binding entry waits for a key of its group"                             // BindingManager.ts:296
	reasonClientPeerFailed    = "Client binding peer registration failed"                                // BindingManager.ts:319
	reasonEstablishedFailed   = "Binding established handler failed"                                     // BindingManager.ts:362
	reasonDormant             = "Binding entry waits for an observer"                                    // BindingManager.ts:388
	reasonGroupPeerFailed     = "Group binding peer registration failed"                                 // BindingManager.ts:447
	reasonInitiatingCASE      = "Connecting to the bound peer"                                           // BindingManager.ts:577
	reasonPeerSetLookupFailed = "PeerSet lookup failed"                                                  // BindingManager.ts:588
	reasonRemovedFailed       = "Binding removed handler failed"                                         // BindingManager.ts:184, :222
	reasonEstablished         = "Binding established"                                                    // BindingManager.ts:351
	reasonRemoved             = "Binding removed"                                                        // BindingManager.ts:173, :211
	reasonClientStackDisabled = "client stack disabled"                                                  // Go-only: the node runs without its client stack
)

// ignoredEntryReason says why an entry selects no client of the source
// endpoint — matter.js ignoredEntryReason (BindingManager.ts:707-720), with
// its four cases. unbindable are the endpoint's clients the entry names but a
// binding never directs; cluster names come from the schema, as matter.js's
// from its model.
func ignoredEntryReason(version *schema.VersionProfile, sourceEndpoint datatype.EndpointNumber, filterCluster datatype.ClusterID, hasFilter bool, unbindable []datatype.ClusterID) string {
	if len(unbindable) == 1 {
		return fmt.Sprintf("Binding entry ignored: a binding does not direct the %s client", clusterName(version, unbindable[0]))
	}
	if len(unbindable) > 0 {
		names := make([]string, 0, len(unbindable))
		for _, c := range unbindable {
			names = append(names, clusterName(version, c))
		}
		return fmt.Sprintf("Binding entry ignored: the clients %s choose their peers without one", strings.Join(names, ", "))
	}
	if !hasFilter {
		return fmt.Sprintf("Binding entry ignored: endpoint %d declares no client", sourceEndpoint)
	}
	return fmt.Sprintf("Binding entry ignored: no %s client on endpoint %d", clusterName(version, filterCluster), sourceEndpoint)
}

// clusterName is the cluster's model name, else its id as matter.js prints
// it (`0x${id.toString(16)}`, BindingManager.ts:718).
func clusterName(version *schema.VersionProfile, id datatype.ClusterID) string {
	if n, ok := version.ClusterName(id); ok {
		return n
	}
	return "0x" + strconv.FormatUint(uint64(id), 16)
}
