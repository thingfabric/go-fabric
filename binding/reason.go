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

// The reasons a binding entry is dropped or waits, matter.js's log
// messages verbatim: this file ports parts of matter.js
// packages/node/src/behaviors/binding/BindingManager.ts at effbe2151, line of each.
const (
	reasonNodeXorGroup        = "Binding entry must have exactly one of node/group"                          // :245
	reasonGroupFabricUnknown  = "Group binding fabric unknown"                                               // :261
	reasonSelfNoEndpoint      = "Self-binding to non-existent endpoint"                                      // :269
	reasonSelfNoServer        = "Self-binding references cluster not installed as server on target endpoint" // :277
	reasonClientNoEndpoint    = "Client binding entry missing endpoint"                                      // :283
	reasonGroupWaitsForKey    = "Group binding waits for the fabric to hold a key for the group"             // :296
	reasonClientPeerFailed    = "Client binding peer registration failed"                                    // :319
	reasonEstablishedFailed   = "Binding established handler failed"                                         // :362
	reasonDormant             = "Binding entry waits until something observes binding.established"           // :388
	reasonGroupPeerFailed     = "Group binding peer registration failed"                                     // :447
	reasonInitiatingCASE      = "Initiating CASE session for bound peer"                                     // :577
	reasonPeerSetLookupFailed = "PeerSet lookup failed"                                                      // :588
	reasonRemovedFailed       = "Binding removed handler failed"                                             // :184, :222
	reasonEstablished         = "Binding established"                                                        // :351
	reasonRemoved             = "Binding removed"                                                            // :173, :211
	reasonClientStackDisabled = "client stack disabled"                                                      // Go-only: the node runs without its client stack
)

// ignoredEntryReason is why an entry resolves to no client of the source
// endpoint, phrased for the developer reading the log — matter.js
// ignoredEntryReason (BindingManager.ts:707-720), its four messages
// verbatim. unbindable are the clients the entry matches that are left
// out as not bindable; cluster names come from the schema, as matter.js's
// from its model.
func ignoredEntryReason(sourceEndpoint datatype.EndpointNumber, filterCluster datatype.ClusterID, hasFilter bool, unbindable []datatype.ClusterID) string {
	if len(unbindable) == 1 {
		return fmt.Sprintf("Ignoring binding entry for cluster %s: we never use this client through a binding", clusterName(unbindable[0]))
	}
	if len(unbindable) > 0 {
		names := make([]string, 0, len(unbindable))
		for _, c := range unbindable {
			names = append(names, clusterName(c))
		}
		return fmt.Sprintf("Ignoring binding entry for clusters %s: we never use these clients through a binding", strings.Join(names, ", "))
	}
	if !hasFilter {
		return fmt.Sprintf("Ignoring binding entry: endpoint %d has no client cluster declared", sourceEndpoint)
	}
	return fmt.Sprintf("Ignoring binding entry for cluster %s: endpoint %d has no client for this cluster declared", clusterName(filterCluster), sourceEndpoint)
}

// clusterName is the cluster's model name, else its id as matter.js prints
// it (`0x${id.toString(16)}`, BindingManager.ts:718).
func clusterName(id datatype.ClusterID) string {
	if n, ok := schema.ClusterName(id); ok {
		return n
	}
	return "0x" + strconv.FormatUint(uint64(id), 16)
}
