// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/cluster/core"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/im"
)

// TestAdmComm_Basic_OpenBasicWindow_FieldShapes: OpenBasicCommissioningWindow
// takes its one field from every shape the dispatcher or a host hands in —
// the generated request by value and by pointer, and the window parameters
// by value and by pointer — and a nil pointer is malformed (InvalidCommand).
func TestAdmComm_Basic_OpenBasicWindow_FieldShapes(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	for name, fields := range map[string]any{
		"request":         admdef.OpenBasicCommissioningWindowRequest{CommissioningTimeout: 200},
		"request pointer": &admdef.OpenBasicCommissioningWindowRequest{CommissioningTimeout: 200},
		"params":          core.OpenWindowParams{CommissioningTimeoutSeconds: 200},
		"params pointer":  &core.OpenWindowParams{CommissioningTimeoutSeconds: 200},
	} {
		ac := newBasicAdmComm()
		ctrl := &fakeWindowController{}
		ac.SetControllerForTest(ctrl)
		if _, err := ac.MatterInvoke(ctx, admCommCmdOpenBasicWindow, fields); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := ctrl.capturedParams; !got.IsBasicWindow || got.CommissioningTimeoutSeconds != 200 {
			t.Errorf("%s: window %+v, want a basic window of 200 s", name, got)
		}
	}
	for name, fields := range map[string]any{
		"nil request pointer": (*admdef.OpenBasicCommissioningWindowRequest)(nil),
		"nil params pointer":  (*core.OpenWindowParams)(nil),
	} {
		ac := newBasicAdmComm()
		ac.SetControllerForTest(&fakeWindowController{})
		if _, err := ac.MatterInvoke(ctx, admCommCmdOpenBasicWindow, fields); specserver.StatusOf(err) != im.StatusInvalidCommand {
			t.Errorf("%s: %v, want InvalidCommand", name, err)
		}
	}
}
