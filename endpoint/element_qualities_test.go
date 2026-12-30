// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestElementQualities: an attribute is Fixed by its cluster's definition, none
// without one, and the six diagnostics clusters are marked.
func TestElementQualities(t *testing.T) {
	t.Parallel()
	d := endpoint.NewTopologyDispatcher(&endpoint.Topology{Version: versiontest.Profile()})
	if !d.AttributeFixed(basicinformation.ClusterID, basicinformation.AttrVendorId) {
		t.Error("BasicInformation.VendorID is not Fixed")
	}
	if d.AttributeFixed(onoff.ClusterID, onoff.AttrOnOff) || d.AttributeFixed(onoff.ClusterID, 0x7777) || d.AttributeFixed(0xFFF1FC99, 0) {
		t.Error("an attribute without the quality, or without a definition, is Fixed")
	}
	for id := datatype.ClusterID(0x0030); id <= 0x0038; id++ {
		if got, want := d.DiagnosticsCluster(id), id >= 0x0032 && id <= 0x0037; got != want {
			t.Errorf("cluster 0x%04X: diagnostics %v, want %v", uint32(id), got, want)
		}
	}
}
