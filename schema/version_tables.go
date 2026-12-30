// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import "thingfabric.dev/go-fabric/datatype"

// tables are the facts of the model a Matter version states, as the methods
// of [VersionProfile] answer them: every table is complete for its version,
// and the profiles of versions that state one alike hold the same map.
// script/generate_matter_schema.go fills a field by its name; each table is
// documented where it is generated.
type tables struct {
	attributeFabricScopes             map[datatype.ClusterID]map[datatype.AttributeID]FabricScope
	attributeNames                    map[datatype.ClusterID]map[datatype.AttributeID]string
	attributeOrder                    map[datatype.ClusterID]map[datatype.AttributeID]int
	attributeReadPrivileges           map[datatype.ClusterID]map[datatype.AttributeID]datatype.Privilege
	attributeWritePrivileges          map[datatype.ClusterID]map[datatype.AttributeID]datatype.Privilege
	baseDeviceTypeDefinitions         []*DeviceTypeDefinition
	changesOmittedAttributes          map[datatype.ClusterID]map[datatype.AttributeID]struct{}
	clusterClassifications            map[datatype.ClusterID]ClusterClass
	clusterFeatures                   map[datatype.ClusterID][]ClusterFeature
	clusterNames                      map[datatype.ClusterID]string
	clusterRevisions                  map[datatype.ClusterID]uint16
	commandNames                      map[datatype.ClusterID]map[datatype.CommandID]string
	deviceTypeDefinitions             map[datatype.DeviceTypeID]*DeviceTypeDefinition
	deviceTypeMandatoryServerClusters map[datatype.DeviceTypeID][]datatype.ClusterID
	deviceTypeNames                   map[datatype.DeviceTypeID]string
	deviceTypeRevisions               map[datatype.DeviceTypeID]uint16
	deviceTypeServerClusters          map[datatype.DeviceTypeID][]datatype.ClusterID
	elevatedInvokePrivileges          map[datatype.ClusterID]map[datatype.CommandID]datatype.Privilege
	eventNames                        map[datatype.ClusterID]map[datatype.EventID]string
	eventScopes                       map[datatype.ClusterID]map[datatype.EventID]EventScope
	fabricScopedInvokePaths           map[datatype.ClusterID]map[datatype.CommandID]struct{}
	fabricScopedWritePaths            map[datatype.ClusterID]map[datatype.AttributeID]struct{}
	globalAttributeOrder              map[datatype.AttributeID]int
	largeMessageCommands              map[datatype.ClusterID]map[datatype.CommandID]struct{}
	readOnlyAttributes                map[datatype.ClusterID]map[datatype.AttributeID]struct{}
	responseCommandNames              map[datatype.ClusterID]map[datatype.CommandID]string
	timedInvokePaths                  map[datatype.ClusterID]map[datatype.CommandID]struct{}
	timedWritePaths                   map[datatype.ClusterID]map[datatype.AttributeID]struct{}
	unbindableClusters                map[datatype.ClusterID]struct{}
}
