// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/action/client/ReadScope.ts (matter.js) — pin lifts are followed function by function.

package client

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// scope tells whether an endpoint and cluster are in scope of a read —
// matter.js ReadScope (packages/protocol/src/action/client/ReadScope.ts:13-52
// at effbe2151).
type scope struct {
	// isRelevant: the read covers some of the cluster, so a version filter
	// for it applies (ReadScope.ts:14-19, :40-43).
	isRelevant func(ep datatype.EndpointNumber, cluster datatype.ClusterID) bool
	// isWildcard: the read covers all of the cluster's attributes, so the
	// report's version is the cluster's (ReadScope.ts:21-26, :45-48).
	isWildcard func(ep datatype.EndpointNumber, cluster datatype.ClusterID) bool
	// fabricFiltered: the read's data was filtered by fabric —
	// isFabricFiltered ?? true (ReadScope.ts:50).
	fabricFiltered bool
	// asks: a path of the request names the endpoint or the cluster (or
	// both) and matches; the full wildcard names neither. The image keeps
	// what the request asked for beside what the peer's structure names
	// ([structure.admit]; review II, R2-P3-ctl-dev-02, owner decision
	// 54). Module's own: matter.js's ReadScope has no such tester.
	asks func(ep datatype.EndpointNumber, cluster datatype.ClusterID) bool
	// asksAttribute: a path of the request names the attribute and neither
	// an endpoint nor a cluster, so it asks for that attribute on every
	// endpoint and cluster (review II, R2-P3-dr-ctl-04). Module's own, as
	// asks.
	asksAttribute func(attr datatype.AttributeID) bool
}

// newScope is the scope of a read of paths — ReadScope(read)
// (ReadScope.ts:38-52), the testers built at once rather than on first use.
func newScope(paths []im.ConcreteAttributePath, noFabricFilter bool) scope {
	return scope{
		isRelevant:     scopeTester(paths, false),
		isWildcard:     scopeTester(paths, true),
		fabricFiltered: !noFabricFilter,
		asks:           askTester(paths),
		asksAttribute:  attributeAskTester(paths),
	}
}

// attributeAskTester is scope.asksAttribute over paths.
func attributeAskTester(paths []im.ConcreteAttributePath) func(attr datatype.AttributeID) bool {
	attrs := map[datatype.AttributeID]bool{}
	for _, p := range paths {
		if p.HasAttribute && !p.HasEndpoint && !p.HasCluster {
			attrs[p.Attribute] = true
		}
	}
	return func(attr datatype.AttributeID) bool { return attrs[attr] }
}

// askTester is scope.asks over paths.
func askTester(paths []im.ConcreteAttributePath) func(ep datatype.EndpointNumber, cluster datatype.ClusterID) bool {
	clusters := map[datatype.ClusterID]bool{}
	endpoints := map[datatype.EndpointNumber]bool{}
	type pair struct {
		ep      datatype.EndpointNumber
		cluster datatype.ClusterID
	}
	pairs := map[pair]bool{}
	for _, p := range paths {
		switch {
		case p.HasEndpoint && p.HasCluster:
			pairs[pair{p.Endpoint, p.Cluster}] = true
		case p.HasEndpoint:
			endpoints[p.Endpoint] = true
		case p.HasCluster:
			clusters[p.Cluster] = true
		}
	}
	return func(ep datatype.EndpointNumber, cluster datatype.ClusterID) bool {
		return endpoints[ep] || clusters[cluster] || pairs[pair{ep, cluster}]
	}
}

// scopeTester is generateScopeTester (ReadScope.ts:54-106): all is the
// "all" requirement, any the "any" one.
func scopeTester(paths []im.ConcreteAttributePath, all bool) func(ep datatype.EndpointNumber, cluster datatype.ClusterID) bool {
	if len(paths) == 0 {
		return isNever
	}
	var wildcardEndpointClusters map[datatype.ClusterID]bool
	var specificEndpointClusters map[datatype.EndpointNumber]map[datatype.ClusterID]bool
	wholeEndpoint := map[datatype.EndpointNumber]bool{}
	for _, p := range paths {
		// A path naming an attribute says nothing of "all"
		// (ReadScope.ts:63-66).
		if p.HasAttribute && all {
			continue
		}
		if !p.HasEndpoint {
			// The full wildcard covers whatever is asked
			// (ReadScope.ts:69-73).
			if !p.HasCluster {
				return isAlways
			}
			// A cluster across every endpoint (ReadScope.ts:75-77).
			if wildcardEndpointClusters == nil {
				wildcardEndpointClusters = map[datatype.ClusterID]bool{}
			}
			wildcardEndpointClusters[p.Cluster] = true
			continue
		}
		// An endpoint with every cluster (ReadScope.ts:80-84).
		if !p.HasCluster {
			wholeEndpoint[p.Endpoint] = true
			continue
		}
		// An endpoint and a cluster without an attribute
		// (ReadScope.ts:86-96).
		if !p.HasAttribute {
			if wholeEndpoint[p.Endpoint] {
				continue
			}
			if specificEndpointClusters == nil {
				specificEndpointClusters = map[datatype.EndpointNumber]map[datatype.ClusterID]bool{}
			}
			if specificEndpointClusters[p.Endpoint] == nil {
				specificEndpointClusters[p.Endpoint] = map[datatype.ClusterID]bool{}
			}
			specificEndpointClusters[p.Endpoint][p.Cluster] = true
		}
	}
	return func(ep datatype.EndpointNumber, cluster datatype.ClusterID) bool {
		if wildcardEndpointClusters[cluster] {
			return true
		}
		return wholeEndpoint[ep] || specificEndpointClusters[ep][cluster]
	}
}

func isNever(datatype.EndpointNumber, datatype.ClusterID) bool { return false }

func isAlways(datatype.EndpointNumber, datatype.ClusterID) bool { return true }
