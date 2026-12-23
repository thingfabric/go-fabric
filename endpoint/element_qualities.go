// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
)

// diagnosticsClusters are the clusters matter.js gives the Diagnostics (K)
// quality, the set WildcardSkipDiagnosticsClusters skips
// (packages/node/src/node/integration/ProtocolService.ts:429 at effbe2151).
// The schema snapshot carries no cluster-level quality, so the set is stated
// here, one line per matter.js element at the pin:
var diagnosticsClusters = map[datatype.ClusterID]struct{}{
	0x0032: {}, // DiagnosticLogs, packages/model/src/standard/elements/diagnostic-logs.element.ts:19
	0x0033: {}, // GeneralDiagnostics, general-diagnostics.element.ts:20
	0x0034: {}, // SoftwareDiagnostics, software-diagnostics.element.ts:20
	0x0035: {}, // ThreadNetworkDiagnostics, thread-network-diagnostics.element.ts:20
	0x0036: {}, // WiFiNetworkDiagnostics, wi-fi-network-diagnostics.element.ts:20
	0x0037: {}, // EthernetNetworkDiagnostics, ethernet-network-diagnostics.element.ts:19
}

// DiagnosticsCluster implements [im.ElementQualities].
func (*TopologyDispatcher) DiagnosticsCluster(cluster datatype.ClusterID) bool {
	_, ok := diagnosticsClusters[cluster]
	return ok
}

// AttributeFixed implements [im.ElementQualities] from the cluster's registered
// definition (spec.Quality.Fixed, matter.js effectiveQuality.fixed). A cluster
// without one has no Fixed attribute beyond the global ones im knows.
func (*TopologyDispatcher) AttributeFixed(cluster datatype.ClusterID, attribute datatype.AttributeID) bool {
	def := spec.Lookup(cluster)
	if def == nil {
		return false
	}
	a := def.Attribute(attribute)
	return a != nil && a.Quality.Fixed
}
