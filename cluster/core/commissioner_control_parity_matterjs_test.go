// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	commctrldef "thingfabric.dev/go-fabric/cluster/spec/commissionercontrol"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
)

// TestCommissionerControlMatchesTheGeneratedDefinition holds the
// CommissionerControl server against matter.js
// commissioner-control.element.ts at 2fc8945be (0x0751, revision 1:
// SupportedDeviceCategories, RequestCommissioningApproval and
// CommissionNode accepted, ReverseOpenCommissioningWindow generated,
// CommissioningRequestResult emitted) — the lists connectedhomeip's
// CommissionerControlCluster.cpp serves too (AcceptedCommands :105-110,
// GeneratedCommands :112-118, FeatureMap 0 :67-68 at 043d5633).
func TestCommissionerControlMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	c, err := NewCommissionerControl(CommissionerControlConfig{
		Version:                   versiontest.Profile(),
		Approver:                  approverFunc(func(context.Context, CommissioningApprovalRequest) (bool, error) { return true, nil }),
		Commissioner:              reverseCommissionerFunc(func(context.Context, ReverseCommissioning) error { return nil }),
		SupportedDeviceCategories: commctrldef.SupportedDeviceCategoryFabricSynchronization,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(context.Background()) }()
	spectest.CheckServer(t, c, commctrldef.Definition(versiontest.Profile()), 0)
	if v, ok := c.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), commctrldef.AttrSupportedDeviceCategories); !ok || v != uint32(commctrldef.SupportedDeviceCategoryFabricSynchronization) {
		t.Fatalf("SupportedDeviceCategories %v %v", v, ok)
	}
	if !c.Emits(commctrldef.EventCommissioningRequestResult) {
		t.Fatal("CommissioningRequestResult not in the description's Events")
	}
	if _, err := NewCommissionerControl(CommissionerControlConfig{Version: versiontest.Profile()}); err == nil {
		t.Error("no approver accepted")
	}
	if _, err := NewCommissionerControl(CommissionerControlConfig{Version: versiontest.Profile(), Approver: approverFunc(nil)}); err == nil {
		t.Error("no commissioner accepted")
	}
}
