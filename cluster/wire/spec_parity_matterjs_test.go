// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package wire_test

import (
	"context"
	"errors"
	"testing"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/im"
)

// TestServersMatchTheGeneratedDefinitions holds AdministratorCommissioning
// against matter.js administrator-commissioning.element.ts:
// FeatureMap and ClusterRevision, the mandatory attributes, commands and
// events listed and nothing disallowed, matter.js's invoke privileges,
// UNSUPPORTED_WRITE on every read-only attribute.
func TestServersMatchTheGeneratedDefinitions(t *testing.T) {
	t.Parallel()
	spectest.CheckServer(t, wire.NewAdministratorCommissioning(), admdef.Definition, 0)
}

// TestSwitchEventsAreTheGeneratedPayloads round-trips the press payloads
// the Switch server emits through the definition's event decoders.
func TestSwitchEventsAreTheGeneratedPayloads(t *testing.T) {
	t.Parallel()
	spectest.RoundTripEvent(t, swdef.Definition, swdef.EventInitialPress, swdef.InitialPressEvent{NewPosition: 1})
	spectest.RoundTripEvent(t, swdef.Definition, swdef.EventLongPress, swdef.LongPressEvent{NewPosition: 1})
	spectest.RoundTripEvent(t, swdef.Definition, swdef.EventShortRelease, swdef.ShortReleaseEvent{PreviousPosition: 1})
	spectest.RoundTripEvent(t, swdef.Definition, swdef.EventLongRelease, swdef.LongReleaseEvent{PreviousPosition: 1})
}

// TestAdmCommTakesTheGeneratedOpenWindowRequest pins that an in-process
// caller may hand OpenCommissioningWindow the generated request: it
// reaches the same PAKE checks as the OpenWindowParams the bridge
// decodes.
func TestAdmCommTakesTheGeneratedOpenWindowRequest(t *testing.T) {
	t.Parallel()
	ctx := im.WithFabricFilter(context.Background(), true, 1)
	ac := wire.NewAdministratorCommissioning()
	ac.SetController(&fakeWindowController{})
	for _, fields := range []any{
		admdef.OpenCommissioningWindowRequest{Iterations: 1},
		&admdef.OpenCommissioningWindowRequest{Iterations: 1},
	} {
		_, err := ac.MatterInvoke(ctx, admdef.CmdOpenCommissioningWindow, fields)
		if sce, ok := errors.AsType[im.MatterClusterStatusError](err); !ok || sce.MatterClusterStatus() != uint8(admdef.StatusCodePakeParameterError) {
			t.Errorf("%T: %v, want PAKEParameterError", fields, err)
		}
	}
	for _, fields := range []any{nil, (*admdef.OpenCommissioningWindowRequest)(nil), (*wire.OpenWindowParams)(nil)} {
		_, err := ac.MatterInvoke(ctx, admdef.CmdOpenCommissioningWindow, fields)
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != im.StatusInvalidCommand {
			t.Errorf("%T: %v, want INVALID_COMMAND", fields, err)
		}
	}
}
