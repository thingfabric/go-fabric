// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// ClusterMatch is a cluster a link from a source endpoint to a target
// endpoint can name ([MatchClusters]).
type ClusterMatch struct {
	Cluster datatype.ClusterID
	// Proposed is a cluster to link unless the user says otherwise. The
	// others are the user's to add.
	Proposed bool
}

// MatchClusters are the clusters a source endpoint is a client of and a
// target endpoint serves, by ascending id: clients is the source's Descriptor
// ClientList, servers the target's ServerList. None is an endpoint pair a
// link does nothing for.
//
// Proposed are the application clusters the schema does not mark as never
// directed by a Binding, so neither Identify nor Groups, which are of another
// class. The mark is matter.js's own (schema.VersionProfile.ClusterBindable).
// matter.js asks the same of a client cluster to tell whether its endpoint
// needs a Binding server (hasBindableApplicationClient,
// packages/model/src/logic/device-types/ResolvedEndpoint.ts:136-146 at
// 2fc8945be). A cluster the schema does not classify, such as a
// manufacturer's own, is matched and not proposed: this module's choice.
func MatchClusters(version *schema.VersionProfile, clients, servers []datatype.ClusterID) []ClusterMatch {
	served := make(map[datatype.ClusterID]struct{}, len(servers))
	for _, c := range servers {
		served[c] = struct{}{}
	}
	var ids []datatype.ClusterID
	for _, c := range clients {
		if has(served, c) {
			ids = append(ids, c)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	out := make([]ClusterMatch, 0, len(ids))
	for _, c := range ids {
		class, _ := version.ClusterClassification(c)
		out = append(out, ClusterMatch{Cluster: c, Proposed: class == schema.ClusterClassApplication && version.ClusterBindable(c)})
	}
	return out
}
