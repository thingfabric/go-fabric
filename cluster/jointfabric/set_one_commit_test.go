// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jointfabric

import (
	"testing"

	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestSetAttributesIsOneCommit: one host set of one attribute is one commit (F-db91886c-10).
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	fx := newAdminFixture(t, AdministratorConfig{})
	paritytest.SetIsOneCommit(t, "*jointfabric.Administrator", fx.a, map[datatype.AttributeID]any{jfadef.AttrAdministratorFabricIndex: uint8(5)})
}
