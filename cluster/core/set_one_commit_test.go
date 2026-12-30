// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesOfOneAttributeIsOneCommit: one host set of one attribute is one commit.
func TestSetAttributesOfOneAttributeIsOneCommit(t *testing.T) {
	t.Parallel()
	paritytest.SetIsOneCommit(t, "*core.Binding", mustNew(core.NewBinding(core.BindingConfig{Version: versiontest.Profile()})), map[datatype.AttributeID]any{
		bindingdef.AttrBinding: []bindingdef.TargetStruct{{Node: new(datatype.NodeID(7)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(6)), FabricIndex: 1}},
	})
}
