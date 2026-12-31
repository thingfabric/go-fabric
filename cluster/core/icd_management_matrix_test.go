// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestICDCommandOutcomes holds, for every way the registration commands can
// go, the status, the attributes reported and the steps of the DataVersion.
// Fabric 1 has one of its two slots taken by node 0x10.
func TestICDCommandOutcomes(t *testing.T) {
	t.Parallel()
	admin, manage := icdInvokeCtx(1, privAdminister), icdInvokeCtx(1, privManage)
	held, wrong := icdKey(1), icdKey(9)
	reg := func(node datatype.NodeID, k []byte, vk *[]byte, ct icddef.ClientTypeEnum) icddef.RegisterClientRequest {
		return icddef.RegisterClientRequest{CheckInNodeId: node, MonitoredSubject: uint64(node), Key: k, VerificationKey: vk, ClientType: ct}
	}
	const undefined icddef.ClientTypeEnum = 9
	clients := []datatype.AttributeID{icddef.AttrRegisteredClients}
	for name, tc := range map[string]struct {
		ctx    context.Context
		cmd    datatype.CommandID
		fields any
		full   bool // the second slot is taken too
		want   contract.Status
		told   []datatype.AttributeID
		moved  uint32
	}{
		"register a new client":                   {admin, icddef.CmdRegisterClient, reg(0x11, icdKey(2), nil, 0), false, 0, clients, 1},
		"register over the last slot":             {admin, icddef.CmdRegisterClient, reg(0x12, icdKey(2), nil, 0), true, contract.StatusResourceExhausted, nil, 0},
		"undefined ClientType over the last slot": {admin, icddef.CmdRegisterClient, reg(0x12, icdKey(2), nil, undefined), true, contract.StatusResourceExhausted, nil, 0},
		"undefined ClientType, a free slot":       {admin, icddef.CmdRegisterClient, reg(0x11, icdKey(2), nil, undefined), false, contract.StatusConstraintError, nil, 0},
		"undefined ClientType, a wrong key":       {manage, icddef.CmdRegisterClient, reg(0x10, icdKey(2), &wrong, undefined), false, contract.StatusFailure, nil, 0},
		"update, the registration as held":        {admin, icddef.CmdRegisterClient, reg(0x10, held, nil, 0), false, 0, nil, 0},
		"update, only the key moves":              {admin, icddef.CmdRegisterClient, reg(0x10, icdKey(2), nil, 0), false, 0, nil, 1},
		"update by Manage without a key":          {manage, icddef.CmdRegisterClient, reg(0x10, held, nil, 0), false, contract.StatusFailure, nil, 0},
		"update by Manage with the held key":      {manage, icddef.CmdRegisterClient, reg(0x10, held, &held, 1), false, 0, clients, 1},
		"without an accessing fabric":             {contract.WithSubject(context.Background(), contract.InternalSubject()), icddef.CmdRegisterClient, reg(0x11, held, nil, 0), false, contract.StatusUnsupportedAccess, nil, 0},
		"unregister":                              {admin, icddef.CmdUnregisterClient, icddef.UnregisterClientRequest{CheckInNodeId: 0x10}, false, 0, clients, 1},
		"unregister an unknown client":            {manage, icddef.CmdUnregisterClient, icddef.UnregisterClientRequest{CheckInNodeId: 0x99}, false, contract.StatusNotFound, nil, 0},
		"unregister by Manage with a wrong key":   {manage, icddef.CmdUnregisterClient, icddef.UnregisterClientRequest{CheckInNodeId: 0x10, VerificationKey: &wrong}, false, contract.StatusFailure, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), ClientsSupportedPerFabric: 2, Store: icdStore(t), Clock: clocktest.New(icdEpoch)})
			if err := s.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			setup := []icddef.RegisterClientRequest{reg(0x10, held, nil, 0)}
			if tc.full {
				setup = append(setup, reg(0x11, icdKey(3), nil, 0))
			}
			for _, r := range setup {
				if _, err := s.MatterInvoke(admin, icddef.CmdRegisterClient, r); err != nil {
					t.Fatal(err)
				}
			}
			var told []datatype.AttributeID
			s.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Attributes...) })
			version := s.MatterDataVersion()
			_, err := s.MatterInvoke(tc.ctx, tc.cmd, tc.fields)
			if (err != nil || tc.want != 0) && icdStatus(err) != tc.want {
				t.Errorf("status %v (%v), want %v", icdStatus(err), err, tc.want)
			}
			if !slices.Equal(told, tc.told) {
				t.Errorf("told of %v, want %v", told, tc.told)
			}
			if got := uint32(s.MatterDataVersion() - version); got != tc.moved {
				t.Errorf("DataVersion moved by %d, want %d", got, tc.moved)
			}
		})
	}
}

// TestICDCounterAdvancesTheDataVersion: a step of the ICDCounter advances the
// DataVersion, so a read filtered by the old one gets the new value; nothing
// is reported, the attribute has quality C.
func TestICDCounterAdvancesTheDataVersion(t *testing.T) {
	t.Parallel()
	s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), Store: icdStore(t), Clock: clocktest.New(icdEpoch)})
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.OnAttributeChange(func(_ context.Context, c contract.Change) { t.Errorf("reported %v", c.Attributes) })
	version := s.MatterDataVersion()
	want := s.Counter().Increment()
	if got, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), icddef.AttrIcdCounter); got != want {
		t.Errorf("ICDCounter %v, want %d", got, want)
	}
	if got := s.MatterDataVersion(); got != version+1 {
		t.Errorf("DataVersion moved by %d, want 1", got-version)
	}
}

// TestICDRegistrationAndModeAreOneChange: a registration that moves the operating
// mode moves both attributes in one change with one advance of the DataVersion, as
// matter.js writes them in the command's transaction: `clients.push(entry)`
// (packages/node/src/behaviors/icd-management/IcdManagementServer.ts:579-583 at
// 2fc8945be), then `#updateOperatingMode`
// (packages/node/src/behaviors/icd-management/IcdManagementServer.ts:502-509 at
// 2fc8945be).
func TestICDRegistrationAndModeAreOneChange(t *testing.T) {
	t.Parallel()
	s := newICDServer(t, core.ICDManagementConfig{
		Version: versiontest.Profile(), Store: icdStore(t), Clock: clocktest.New(icdEpoch), ActiveModeThreshold: 5000,
		Features:                  icddef.FeatureDynamicSitLitSupport | icddef.FeatureLongIdleTimeSupport | icddef.FeatureUserActiveModeTrigger | icddef.FeatureCheckInProtocolSupport,
		UserActiveModeTriggerHint: icddef.UserActiveModeTriggerPowerCycle, OperatingMode: new(icddef.OperatingModeSit),
	})
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	var told [][]datatype.AttributeID
	s.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Attributes) })
	want := []datatype.AttributeID{icddef.AttrRegisteredClients, icddef.AttrOperatingMode}
	for _, step := range []struct {
		cmd    datatype.CommandID
		fields any
	}{
		{icddef.CmdRegisterClient, icddef.RegisterClientRequest{CheckInNodeId: 0x10, MonitoredSubject: 0x10, Key: icdKey(1)}},
		{icddef.CmdUnregisterClient, icddef.UnregisterClientRequest{CheckInNodeId: 0x10}},
	} {
		told = nil
		version := s.MatterDataVersion()
		if _, err := s.MatterInvoke(icdInvokeCtx(1, privAdminister), step.cmd, step.fields); err != nil {
			t.Fatal(err)
		}
		if len(told) != 1 || !slices.Equal(told[0], want) || s.MatterDataVersion() != version+1 {
			t.Errorf("command 0x%02X told %v and advanced by %d, want one change of %v and 1", step.cmd, told, s.MatterDataVersion()-version, want)
		}
	}
}
