// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jointfabric

import (
	"testing"

	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of one attribute is one commit.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	paritytest.SetIsOneCommit(t, "*jointfabric.Administrator", fx.a, map[datatype.AttributeID]any{jfadef.AttrAdministratorFabricIndex: uint8(5)})
}
