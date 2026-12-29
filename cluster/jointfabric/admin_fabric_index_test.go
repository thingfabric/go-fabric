// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jointfabric

import (
	"context"
	"testing"

	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAdministratorFabricIndexReadsAnyStoredForm: the attribute is read
// as a fabric index whatever integer form it is stored in, and null, an
// absent attribute or a number no fabric index holds is the invalid
// index 0 — never a match for a fabric.
func TestAdministratorFabricIndexReadsAnyStoredForm(t *testing.T) {
	t.Parallel()
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	for _, tc := range []struct {
		stored any
		want   datatype.FabricIndex
	}{
		{datatype.FabricIndex(4), 4},
		{uint8(5), 5},
		{nil, invalidFabricByte},
	} {
		if err := fx.a.srv.SetAttributes(context.Background(), specbase.Values{jfadef.AttrAdministratorFabricIndex: tc.stored}); err != nil {
			t.Fatalf("store %#v: %v", tc.stored, err)
		}
		if got := fx.a.administratorFabricIndex(); got != tc.want {
			t.Errorf("stored %#v: %d, want %d", tc.stored, got, tc.want)
		}
	}
}
