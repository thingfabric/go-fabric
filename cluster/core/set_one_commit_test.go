// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestSetAttributesOfOneAttributeIsOneCommit: one host set of one attribute is one commit (F-db91886c-10).
func TestSetAttributesOfOneAttributeIsOneCommit(t *testing.T) {
	t.Parallel()
	paritytest.SetIsOneCommit(t, "*core.Binding", mustNew(core.NewBinding(core.BindingConfig{})), map[datatype.AttributeID]any{
		bindingdef.AttrBinding: []core.TargetStruct{{Node: 7, Endpoint: 1, Cluster: 6, FabricIndex: 1}},
	})
}
