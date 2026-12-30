// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestFabricIcdDeviceRole is the device's half of matter.js
// packages/protocol/test/icd/FabricIcdTest.ts:23-54 at 2fc8945be, on the
// registrations the ICDManagement server holds; the controller's half is
// icd's TestFabricIcdControllerRole.
func TestFabricIcdDeviceRole(t *testing.T) {
	t.Parallel()
	const a, b, third = datatype.NodeID(1), datatype.NodeID(2), datatype.NodeID(3)
	rig := func(t *testing.T) (*core.ICDManagement, func(fabric datatype.FabricIndex, node datatype.NodeID, subject uint64, key []byte, ct icddef.ClientTypeEnum), func(fabric datatype.FabricIndex, node datatype.NodeID)) {
		t.Helper()
		s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), ClientsSupportedPerFabric: 3, Store: icdStore(t), Clock: clocktest.New(icdEpoch)})
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		register := func(fabric datatype.FabricIndex, node datatype.NodeID, subject uint64, key []byte, ct icddef.ClientTypeEnum) {
			if _, err := s.MatterInvoke(icdInvokeCtx(fabric, privAdminister), icddef.CmdRegisterClient, icddef.RegisterClientRequest{
				CheckInNodeId: node, MonitoredSubject: subject, Key: key, ClientType: ct,
			}); err != nil {
				t.Fatal(err)
			}
		}
		unregister := func(fabric datatype.FabricIndex, node datatype.NodeID) {
			if _, err := s.MatterInvoke(icdInvokeCtx(fabric, privAdminister), icddef.CmdUnregisterClient, icddef.UnregisterClientRequest{CheckInNodeId: node}); err != nil {
				t.Fatal(err)
			}
		}
		return s, register, unregister
	}
	nodes := func(regs []icd.Registration) []datatype.NodeID {
		out := make([]datatype.NodeID, 0, len(regs))
		for _, r := range regs {
			out = append(out, r.CheckInNodeID)
		}
		return out
	}

	t.Run("stores, lists and removes registrations", func(t *testing.T) {
		t.Parallel()
		s, register, unregister := rig(t)
		register(1, a, 1, icdKey(1), icddef.ClientTypePermanent)
		if got := s.Registrations(1); len(got) != 1 {
			t.Fatalf("%d registrations", len(got))
		}
		unregister(1, a)
		if got := s.Registrations(1); len(got) != 0 {
			t.Fatalf("%d registrations", len(got))
		}
	})

	t.Run("replaces registration for the same checkInNodeId", func(t *testing.T) {
		t.Parallel()
		s, register, _ := rig(t)
		register(1, a, 1, icdKey(1), icddef.ClientTypePermanent)
		register(1, a, 7, icdKey(2), icddef.ClientTypeEphemeral)
		got := s.Registrations(1)
		if len(got) != 1 || got[0].MonitoredSubject != 7 || got[0].ClientType != icd.ClientEphemeral || !bytes.Equal(got[0].Key, icdKey(2)) {
			t.Fatalf("%+v", got)
		}
	})

	// Two fabrics register in turns: each fabric's list keeps its own order,
	// a replaced client its place, and a fabric whose last client left holds
	// nothing.
	t.Run("lists each fabric in registration order", func(t *testing.T) {
		t.Parallel()
		s, register, unregister := rig(t)
		register(2, a, 1, icdKey(1), icddef.ClientTypePermanent)
		register(1, third, 1, icdKey(2), icddef.ClientTypePermanent)
		register(2, b, 1, icdKey(3), icddef.ClientTypePermanent)
		register(1, a, 1, icdKey(4), icddef.ClientTypePermanent)
		register(1, third, 9, icdKey(5), icddef.ClientTypePermanent)
		if got := nodes(s.Registrations(1)); !slices.Equal(got, []datatype.NodeID{third, a}) {
			t.Fatalf("fabric 1 = %v", got)
		}
		if got := nodes(s.Registrations(2)); !slices.Equal(got, []datatype.NodeID{a, b}) {
			t.Fatalf("fabric 2 = %v", got)
		}
		// What a caller does to a key it got does not reach the server's.
		s.Registrations(1)[0].Key[0] ^= 0xFF
		if got := s.Registrations(1)[0].Key; !bytes.Equal(got, icdKey(5)) {
			t.Fatalf("key = %x", got)
		}
		unregister(1, a)
		unregister(1, third)
		if got := s.MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{2}) {
			t.Fatalf("held fabrics = %v, want 2 alone", got)
		}
	})
}
