// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/im"
)

// TestAdmCommMatchesTheGeneratedDefinition holds AdministratorCommissioning
// against matter.js administrator-commissioning.element.ts:
// FeatureMap and ClusterRevision, the mandatory attributes, commands and
// events listed and nothing disallowed, matter.js's invoke privileges,
// UNSUPPORTED_WRITE on every read-only attribute.
func TestAdmCommMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	spectest.CheckServer(t, core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{Version: versiontest.Profile(), FailSafeArmed: neverArmed}), admdef.Definition(versiontest.Profile()), 0)
}

// TestAdmCommTakesTheGeneratedOpenWindowRequest: OpenCommissioningWindow takes
// its generated request, by value or pointer, to the PAKE checks; anything
// else, the port's own OpenWindowParams included, is INVALID_COMMAND.
func TestAdmCommTakesTheGeneratedOpenWindowRequest(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	ac := core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{Version: versiontest.Profile(), FailSafeArmed: neverArmed})
	ac.SetControllerForTest(&fakeWindowController{})
	for _, fields := range []any{
		admdef.OpenCommissioningWindowRequest{Iterations: 1},
		&admdef.OpenCommissioningWindowRequest{Iterations: 1},
	} {
		_, err := ac.MatterInvoke(ctx, admdef.CmdOpenCommissioningWindow, fields)
		if sce, ok := errors.AsType[im.MatterClusterStatusError](err); !ok || !clusterStatusIs(sce, uint8(admdef.StatusCodePakeParameterError)) {
			t.Errorf("%T: %v, want PAKEParameterError", fields, err)
		}
	}
	for _, fields := range []any{nil, (*admdef.OpenCommissioningWindowRequest)(nil), core.OpenWindowParams{}} {
		_, err := ac.MatterInvoke(ctx, admdef.CmdOpenCommissioningWindow, fields)
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusInvalidCommand {
			t.Errorf("%T: %v, want INVALID_COMMAND", fields, err)
		}
	}
}
