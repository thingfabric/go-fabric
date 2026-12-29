// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import (
	"fmt"
	"os"
	"testing"

	"thingfabric.dev/go-fabric/internal/canonical"
)

// TestTableDigests holds every generated table of Matter 1.6, and each of
// its device type definitions, to the digest recorded before the tables
// were kept by version (ADR 0039): a version beside it moves none of them.
// A digest that differs is a fact that changed: the record is written anew
// only with a snapshot that changes what 1.6 states, never to make this
// test pass.
func TestTableDigests(t *testing.T) {
	t.Parallel()
	got := map[string]string{}
	for name, table := range map[string]any{
		"attributeWritePrivileges":          attributeWritePrivileges,
		"attributeReadPrivileges":           attributeReadPrivileges,
		"changesOmittedAttributes":          changesOmittedAttributes,
		"fabricScopedWritePaths":            fabricScopedWritePaths,
		"readOnlyAttributes":                readOnlyAttributes,
		"attributeOrder":                    attributeOrder,
		"globalAttributeOrder":              globalAttributeOrder,
		"clusterRevisions":                  clusterRevisions,
		"clusterNames":                      clusterNames,
		"baseDeviceTypeDefinitions":         baseDeviceTypeDefinitions,
		"clusterFeatures":                   clusterFeatures,
		"clusterClassifications":            clusterClassifications,
		"unbindableClusters":                unbindableClusters,
		"deviceTypeRevisions":               deviceTypeRevisions,
		"deviceTypeNames":                   deviceTypeNames,
		"deviceTypeServerClusters":          deviceTypeServerClusters,
		"deviceTypeMandatoryServerClusters": deviceTypeMandatoryServerClusters,
		"attributeNames":                    attributeNames,
		"commandNames":                      commandNames,
		"responseCommandNames":              responseCommandNames,
		"eventNames":                        eventNames,
		"attributeFabricScopes":             attributeFabricScopes,
		"eventScopes":                       eventScopes,
		"fabricScopedInvokePaths":           fabricScopedInvokePaths,
		"elevatedInvokePrivileges":          elevatedInvokePrivileges,
		"largeMessageCommands":              largeMessageCommands,
		"levels":                            levels,
		"deviceTypeLevels":                  deviceTypeLevels,
		"clusterLevels":                     clusterLevels,
		"globalAttributeNames":              globalAttributeNames,
		"timedInvokePaths":                  timedInvokePaths,
		"timedWritePaths":                   timedWritePaths,
	} {
		got[name] = canonical.Digest(table)
	}
	for id, def := range deviceTypeDefinitions {
		got[fmt.Sprintf("deviceTypeDefinitions 0x%04X %s", id, def.Name)] = canonical.Digest(def)
	}
	record, err := os.ReadFile("testdata/tables-1.6.tsv")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range canonical.Differences(string(record), got) {
		t.Error(d)
	}
}
